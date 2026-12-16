// Package jobs gère les analyses et les tâches de téléchargement : file
// d'attente (une tâche à la fois), propriété par utilisateur, progression,
// annulation et nettoyage du dossier de travail.
//
// Les WAV ne sont pas stockés : chaque morceau converti est remis au
// navigateur (Stream) puis supprimé aussitôt. La conversion n'a jamais plus
// d'un morceau d'avance sur l'envoi, donc la carte SD contient au plus deux
// morceaux à la fois, quelle que soit la taille de la playlist.
// Tout est en mémoire : un redémarrage efface les tâches (c'est voulu).
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"playlist-downloader/internal/downloader"
	"playlist-downloader/internal/validate"
)

type Config struct {
	WorkDir          string
	MaxTracks        int
	MaxTrackDuration time.Duration
	MaxJobBytes      int64 // volume total d'un téléchargement (envoyé, pas stocké)
	MinFreeBytes     int64
	MaxQueued        int           // tâches en attente (hors tâche en cours)
	TTL              time.Duration // conservation du récapitulatif (sans fichiers) après la fin
	AbandonAfter     time.Duration // annulation d'une tâche que plus personne ne suit ou ne récupère
	InspectionTTL    time.Duration
	MaxInspections   int // analyses simultanées (processus yt-dlp)
}

// Error : erreur métier avec son code HTTP et un message présentable.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

func newErr(status int, format string, a ...any) *Error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, a...)}
}

var ErrNotFound = &Error{Status: 404, Msg: "tâche introuvable ou expirée"}

// États d'une tâche et d'un morceau.
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobDone      = "done"      // au moins un morceau envoyé
	JobFailed    = "failed"    // aucun morceau converti
	JobCancelled = "cancelled" // annulée ou envoi interrompu (fichiers supprimés)

	TrackPending     = "pending"
	TrackDownloading = "downloading"
	TrackConverting  = "converting"
	TrackReady       = "ready"   // converti, attend le navigateur
	TrackSending     = "sending" // en cours d'envoi au navigateur
	TrackDone        = "done"    // envoyé (et supprimé du serveur)
	TrackError       = "error"
	TrackSkipped     = "skipped"
)

// AuditFunc enregistre un lancement de tâche (journal minimal).
type AuditFunc func(userID int64, host string, tracks int)

type inspection struct {
	id      string
	owner   int64
	url     string
	host    string
	created time.Time
	data    *downloader.Inspection
}

type Track struct {
	Index    int     `json:"index"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Duration float64 `json:"duration"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error,omitempty"`
	FileName string  `json:"file_name,omitempty"`
	Size     int64   `json:"size,omitempty"`

	url  string
	path string
}

type Job struct {
	id         string
	owner      int64
	title      string
	album      string // titre de la playlist (étiquette album), vide pour un titre seul
	format     downloader.Format
	state      string
	createdAt  time.Time
	finishedAt time.Time
	tracks     []*Track
	dir        string
	ctx        context.Context
	cancel     context.CancelFunc
	lastSeen   time.Time
	discard    bool // supprimer fichiers et tâche dès l'arrêt (annulation)
	changed    chan struct{}

	// Remise des morceaux convertis au navigateur (canal sans tampon : la
	// conversion attend que l'envoi précédent ait commencé).
	handoff      chan *Track
	claimed      bool          // un navigateur reçoit les fichiers
	waitingSince time.Time     // un morceau attend un navigateur depuis…
	streamDone   chan struct{} // fermé à la fin de l'envoi
}

// View : instantané d'une tâche, renvoyé au client.
type View struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Format        string     `json:"format"`
	FormatLabel   string     `json:"format_label"`
	State         string     `json:"state"`
	QueuePosition int        `json:"queue_position,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	Ready         bool       `json:"ready"`     // un morceau attend : le navigateur doit lancer le téléchargement
	Streaming     bool       `json:"streaming"` // un navigateur reçoit les fichiers
	Single        bool       `json:"single"`    // un seul morceau : WAV direct plutôt qu'un zip
	Done          int        `json:"done"`
	Failed        int        `json:"failed"`
	TotalSize     int64      `json:"total_size"`
	Tracks        []Track    `json:"tracks"`
}

func (v *View) Finished() bool {
	return v.State == JobDone || v.State == JobFailed || v.State == JobCancelled
}

// InspectionView : résultat d'analyse renvoyé au client.
type InspectionView struct {
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	IsPlaylist bool        `json:"is_playlist"`
	Truncated  bool        `json:"truncated"`
	MaxTracks  int         `json:"max_tracks"`
	Tracks     []TrackInfo `json:"tracks"`
}

type TrackInfo struct {
	Index       int     `json:"index"`
	Title       string  `json:"title"`
	Artist      string  `json:"artist"`
	Duration    float64 `json:"duration"`
	Thumbnail   string  `json:"thumbnail,omitempty"`
	Unavailable string  `json:"unavailable,omitempty"`
}

type Manager struct {
	cfg        Config
	tool       downloader.Tool
	audit      AuditFunc
	now        func() time.Time
	freeSpace  func(string) (uint64, error)
	inspectSem chan struct{}

	mu          sync.Mutex
	inspections map[string]*inspection
	jobs        map[string]*Job
	pending     []*Job
	running     *Job
	lastSuccess time.Time
	wake        chan struct{}
	closed      bool
}

func New(cfg Config, tool downloader.Tool, audit AuditFunc) *Manager {
	if cfg.InspectionTTL <= 0 {
		cfg.InspectionTTL = 30 * time.Minute
	}
	if cfg.MaxInspections <= 0 {
		cfg.MaxInspections = 2
	}
	if audit == nil {
		audit = func(int64, string, int) {}
	}
	return &Manager{
		cfg:         cfg,
		tool:        tool,
		audit:       audit,
		now:         time.Now,
		freeSpace:   FreeSpace,
		inspectSem:  make(chan struct{}, cfg.MaxInspections),
		inspections: map[string]*inspection{},
		jobs:        map[string]*Job{},
		wake:        make(chan struct{}, 1),
	}
}

func newID() string {
	b := make([]byte, 16) // 128 bits, non devinable
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ---------------------------------------------------------------- analyse

// Inspect valide l'URL, liste les morceaux et garde le résultat côté serveur :
// le client ne renvoie ensuite que des numéros de morceaux, jamais d'URL.
func (m *Manager) Inspect(ctx context.Context, userID int64, rawURL string) (*InspectionView, error) {
	u, _, err := validate.SourceURL(rawURL)
	if err != nil {
		return nil, newErr(400, "%s", capitalize(err.Error()))
	}
	select {
	case m.inspectSem <- struct{}{}:
		defer func() { <-m.inspectSem }()
	default:
		return nil, newErr(503, "Serveur occupé par d'autres analyses, réessayez dans quelques secondes")
	}
	data, err := m.tool.Inspect(ctx, u, m.cfg.MaxTracks)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var ue *downloader.UserError
		if errors.As(err, &ue) {
			log.Printf("analyse %s : %s (%s)", hostOf(u), ue.Msg, ue.Detail)
		}
		return nil, newErr(422, "%s", downloader.Message(err))
	}
	if len(data.Entries) == 0 {
		return nil, newErr(422, "Aucun morceau trouvé à cette adresse")
	}

	maxSec := m.cfg.MaxTrackDuration.Seconds()
	for i := range data.Entries {
		e := &data.Entries[i]
		if e.Unavailable == "" && e.Duration > maxSec {
			e.Unavailable = fmt.Sprintf("trop long (plus de %d min)", int(m.cfg.MaxTrackDuration.Minutes()))
		}
		if e.Unavailable == "" && e.URL == "" {
			e.Unavailable = "adresse du morceau introuvable"
		}
	}

	ins := &inspection{id: newID(), owner: userID, url: u, host: hostOf(u), created: m.now(), data: data}
	m.mu.Lock()
	// Au plus 3 analyses gardées par utilisateur (mémoire bornée).
	var mine []*inspection
	for _, x := range m.inspections {
		if x.owner == userID {
			mine = append(mine, x)
		}
	}
	for len(mine) >= 3 {
		oldest := 0
		for i, x := range mine {
			if x.created.Before(mine[oldest].created) {
				oldest = i
			}
		}
		delete(m.inspections, mine[oldest].id)
		mine = append(mine[:oldest], mine[oldest+1:]...)
	}
	m.inspections[ins.id] = ins
	m.mu.Unlock()

	v := &InspectionView{ID: ins.id, Title: data.Title, IsPlaylist: data.IsPlaylist, Truncated: data.Truncated, MaxTracks: m.cfg.MaxTracks}
	for _, e := range data.Entries {
		v.Tracks = append(v.Tracks, TrackInfo{Index: e.Index, Title: e.Title, Artist: e.Artist, Duration: e.Duration, Thumbnail: e.Thumbnail, Unavailable: e.Unavailable})
	}
	return v, nil
}

// ---------------------------------------------------------------- création

// Create lance une tâche à partir d'une analyse de l'utilisateur.
func (m *Manager) Create(userID int64, inspectionID string, items []int, formatID string) (*View, error) {
	f, ok := downloader.FormatByID(formatID)
	if !ok {
		return nil, newErr(400, "Format inconnu")
	}
	if len(items) == 0 {
		return nil, newErr(400, "Aucun morceau sélectionné")
	}
	if len(items) > m.cfg.MaxTracks {
		return nil, newErr(400, "%d morceaux maximum par téléchargement", m.cfg.MaxTracks)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, newErr(503, "Service en cours d'arrêt")
	}
	ins := m.inspections[inspectionID]
	if ins == nil || ins.owner != userID {
		return nil, newErr(404, "Analyse introuvable ou expirée : relancez l'analyse")
	}
	for _, j := range m.jobs {
		if j.owner == userID && (j.state == JobQueued || j.state == JobRunning) {
			return nil, newErr(409, "Vous avez déjà un téléchargement en cours : attendez sa fin ou annulez-le")
		}
	}
	if len(m.pending) >= m.cfg.MaxQueued {
		return nil, newErr(503, "File d'attente pleine : réessayez dans quelques minutes")
	}

	byIndex := map[int]downloader.Entry{}
	for _, e := range ins.data.Entries {
		byIndex[e.Index] = e
	}
	seen := map[int]bool{}
	var tracks []*Track
	var estimated, largest int64
	for _, idx := range items {
		e, ok := byIndex[idx]
		if !ok || seen[idx] {
			return nil, newErr(400, "Sélection invalide")
		}
		seen[idx] = true
		if e.Unavailable != "" {
			return nil, newErr(400, "Le morceau %d n'est pas téléchargeable (%s)", idx, e.Unavailable)
		}
		est := estimateBytes(e.Duration, f)
		estimated += est
		largest = max(largest, est)
		tracks = append(tracks, &Track{Index: e.Index, Title: e.Title, Artist: e.Artist, Duration: e.Duration, State: TrackPending, url: e.URL})
	}
	slices.SortFunc(tracks, func(a, b *Track) int { return a.Index - b.Index }) // ordre de la playlist
	if estimated > m.cfg.MaxJobBytes {
		return nil, newErr(413, "Sélection trop volumineuse (≈ %s en WAV, maximum %s par téléchargement) : choisissez moins de morceaux",
			humanBytes(estimated), humanBytes(m.cfg.MaxJobBytes))
	}
	// Au plus deux morceaux sur le disque à la fois (un envoyé, un prêt).
	if free, err := m.freeSpace(m.cfg.WorkDir); err == nil && int64(min(free, math.MaxInt64)) < 2*largest+m.cfg.MinFreeBytes {
		return nil, newErr(507, "Espace disque insuffisant sur le serveur : réessayez plus tard")
	}

	id := newID()
	dir := filepath.Join(m.cfg.WorkDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("création de %s : %v", dir, err)
		return nil, newErr(500, "Erreur interne (dossier de travail)")
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := m.now()
	j := &Job{
		id: id, owner: userID, title: ins.data.Title, format: f, state: JobQueued,
		createdAt: now, lastSeen: now, tracks: tracks, dir: dir,
		ctx: ctx, cancel: cancel, changed: make(chan struct{}),
		handoff: make(chan *Track), streamDone: make(chan struct{}),
	}
	if ins.data.IsPlaylist {
		j.album = ins.data.Title
	}
	m.jobs[id] = j
	m.pending = append(m.pending, j)
	m.audit(userID, ins.host, len(tracks))
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return m.viewLocked(j), nil
}

func estimateBytes(duration float64, f downloader.Format) int64 {
	if duration <= 0 {
		duration = 300 // durée inconnue : on compte 5 minutes
	}
	return int64(duration*float64(f.BytesPerSecond)) + 44
}

// ---------------------------------------------------------------- exécution

// Run traite la file, une tâche à la fois, jusqu'à l'annulation de ctx.
func (m *Manager) Run(ctx context.Context) {
	for {
		m.mu.Lock()
		var j *Job
		if len(m.pending) > 0 {
			j = m.pending[0]
			m.pending = m.pending[1:]
			m.running = j
			j.state = JobRunning
			m.notifyLocked(j)
			for _, p := range m.pending {
				m.notifyLocked(p) // positions dans la file
			}
		}
		m.mu.Unlock()
		if j == nil {
			select {
			case <-m.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		m.process(j)
	}
}

func (m *Manager) process(j *Job) {
	var total int64
	width := 2 // numérotation 01, 02… (003 au-delà de 99 morceaux)
	for _, t := range j.tracks {
		width = max(width, len(strconv.Itoa(t.Index)))
	}

	for _, t := range j.tracks {
		if j.ctx.Err() != nil {
			break
		}
		need := estimateBytes(t.Duration, j.format)
		if total+need > m.cfg.MaxJobBytes {
			m.fail(j, t, "Taille maximale du téléchargement atteinte")
			continue
		}
		if free, err := m.freeSpace(m.cfg.WorkDir); err == nil && int64(min(free, math.MaxInt64)) < need+m.cfg.MinFreeBytes {
			m.fail(j, t, "Espace disque insuffisant sur le serveur")
			continue
		}

		base := fmt.Sprintf("%0*d", width, t.Index)
		m.setState(j, t, TrackDownloading)
		got, err := m.tool.Fetch(j.ctx, t.url, j.dir, base, m.cfg.MaxTrackDuration, m.progress(j, t))
		if err != nil {
			m.trackError(j, t, err)
			continue
		}
		src, meta := got.Path, got.Meta
		// Les informations complètes remplacent celles de l'analyse rapide
		// (une playlist SoundCloud n'y donne que l'adresse des morceaux).
		m.mu.Lock()
		if meta.Title != "" {
			t.Title = meta.Title
		}
		if meta.Artist != "" {
			t.Artist = meta.Artist
		}
		if t.Duration <= 0 {
			t.Duration = got.Duration
		}
		t.State, t.Progress = TrackConverting, 0
		m.notifyLocked(j)
		m.mu.Unlock()
		meta.Title, meta.Artist = t.Title, t.Artist
		if j.album != "" {
			meta.Album, meta.Track = j.album, strconv.Itoa(t.Index)
		}
		if meta.Comment == "" {
			meta.Comment = t.url
		}
		dst := filepath.Join(j.dir, base+".wav")
		err = m.tool.Convert(j.ctx, src, dst, j.format, meta, t.Duration, m.progress(j, t))
		_ = os.Remove(src)
		if err != nil {
			_ = os.Remove(dst)
			m.trackError(j, t, err)
			continue
		}
		st, err := os.Stat(dst)
		if err != nil {
			m.trackError(j, t, err)
			continue
		}
		if total+st.Size() > m.cfg.MaxJobBytes {
			_ = os.Remove(dst)
			m.fail(j, t, "Taille maximale du téléchargement atteinte")
			continue
		}
		total += st.Size()

		name := t.Title
		if t.Artist != "" && !strings.Contains(strings.ToLower(t.Title), strings.ToLower(t.Artist)) {
			name = t.Artist + " - " + t.Title
		}
		m.mu.Lock()
		t.State, t.Progress, t.path, t.Size = TrackReady, 0, dst, st.Size()
		if len(j.tracks) == 1 {
			t.FileName = validate.FileName(name, 150) + ".wav"
		} else {
			t.FileName = validate.FileName(base+" - "+name, 150) + ".wav"
		}
		if !j.claimed {
			j.waitingSince = m.now()
		}
		m.notifyLocked(j)
		m.mu.Unlock()

		// Attend que le navigateur prenne ce morceau avant de convertir le
		// suivant : jamais plus d'un morceau d'avance sur l'envoi.
		select {
		case j.handoff <- t:
		case <-j.ctx.Done():
		}
	}
	close(j.handoff)

	m.mu.Lock()
	claimed := j.claimed
	m.mu.Unlock()
	if claimed {
		select { // laisse finir l'envoi du dernier morceau
		case <-j.streamDone:
		case <-j.ctx.Done():
		}
	}
	if err := os.RemoveAll(j.dir); err != nil {
		log.Printf("suppression de %s : %v", j.dir, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = nil
	done := 0
	for _, t := range j.tracks {
		t.path = ""
		switch t.State {
		case TrackDone:
			done++
		case TrackPending, TrackDownloading, TrackConverting, TrackReady, TrackSending:
			t.State, t.Progress = TrackSkipped, 0
		}
	}
	j.finishedAt = m.now()
	switch {
	case j.ctx.Err() != nil:
		j.state = JobCancelled
	case done > 0:
		j.state = JobDone
		m.lastSuccess = j.finishedAt
	default:
		j.state = JobFailed
	}
	j.claimed, j.waitingSince = false, time.Time{}
	if j.discard || j.state == JobCancelled {
		m.removeLocked(j)
	}
	m.notifyLocked(j)
}

func (m *Manager) progress(j *Job, t *Track) func(float64) {
	return func(p float64) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if p >= 1 || p-t.Progress >= 0.01 {
			t.Progress = min(max(p, 0), 1)
			m.notifyLocked(j)
		}
	}
}

func (m *Manager) setState(j *Job, t *Track, s string) {
	m.mu.Lock()
	t.State, t.Progress = s, 0
	m.notifyLocked(j)
	m.mu.Unlock()
}

func (m *Manager) fail(j *Job, t *Track, msg string) {
	m.mu.Lock()
	t.State, t.Progress, t.Error = TrackError, 0, msg
	m.notifyLocked(j)
	m.mu.Unlock()
}

func (m *Manager) trackError(j *Job, t *Track, err error) {
	if j.ctx.Err() != nil {
		return // annulation : l'état final est posé à la fin de process
	}
	var ue *downloader.UserError
	if errors.As(err, &ue) && ue.Detail != "" {
		log.Printf("tâche %s, morceau %d : %s (%s)", j.id[:8], t.Index, ue.Msg, ue.Detail)
	} else {
		log.Printf("tâche %s, morceau %d : %v", j.id[:8], t.Index, err)
	}
	m.fail(j, t, downloader.Message(err))
}

// notifyLocked réveille les abonnés (flux SSE) de la tâche.
func (m *Manager) notifyLocked(j *Job) {
	close(j.changed)
	j.changed = make(chan struct{})
}

// removeLocked supprime les fichiers et oublie la tâche.
func (m *Manager) removeLocked(j *Job) {
	if err := os.RemoveAll(j.dir); err != nil {
		log.Printf("suppression de %s : %v", j.dir, err)
	}
	for _, t := range j.tracks {
		t.path = ""
	}
	delete(m.jobs, j.id)
}

// ---------------------------------------------------------------- lecture

func (m *Manager) viewLocked(j *Job) *View {
	v := &View{
		ID: j.id, Title: j.title, Format: j.format.ID, FormatLabel: j.format.Label,
		State: j.state, CreatedAt: j.createdAt, Tracks: make([]Track, len(j.tracks)),
	}
	if j.state == JobQueued {
		for i, p := range m.pending {
			if p == j {
				v.QueuePosition = i + 1
				if m.running != nil {
					v.QueuePosition++
				}
			}
		}
	}
	if !j.finishedAt.IsZero() {
		fin := j.finishedAt
		v.FinishedAt = &fin
	}
	v.Single = len(j.tracks) == 1
	v.Streaming = j.claimed
	for i, t := range j.tracks {
		v.Tracks[i] = *t
		if t.State == TrackReady && !j.claimed {
			v.Ready = true
		}
		switch t.State {
		case TrackDone:
			v.Done++
			v.TotalSize += t.Size
		case TrackError:
			v.Failed++
		}
	}
	return v
}

// owned renvoie la tâche si l'utilisateur en est propriétaire (ou admin).
// Une tâche d'autrui est « introuvable » : on ne révèle pas son existence.
func (m *Manager) ownedLocked(userID int64, admin bool, id string) (*Job, error) {
	j := m.jobs[id]
	if j == nil || (j.owner != userID && !admin) {
		return nil, ErrNotFound
	}
	return j, nil
}

// Get renvoie l'état d'une tâche et marque qu'elle est suivie.
func (m *Manager) Get(userID int64, admin bool, id string) (*View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, err := m.ownedLocked(userID, admin, id)
	if err != nil {
		return nil, err
	}
	j.lastSeen = m.now()
	return m.viewLocked(j), nil
}

// Watch renvoie l'état courant et un canal fermé au prochain changement.
func (m *Manager) Watch(userID int64, admin bool, id string) (*View, <-chan struct{}, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, err := m.ownedLocked(userID, admin, id)
	if err != nil {
		return nil, nil, err
	}
	j.lastSeen = m.now()
	return m.viewLocked(j), j.changed, nil
}

// List renvoie les tâches de l'utilisateur, la plus récente d'abord.
func (m *Manager) List(userID int64) []*View {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*View
	for _, j := range m.jobs {
		if j.owner == userID {
			out = append(out, m.viewLocked(j))
		}
	}
	slices.SortFunc(out, func(a, b *View) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out
}

// File : morceau converti, prêt à être envoyé.
type File struct {
	Path string
	Name string
	Size int64
}

// Stream remet au navigateur les morceaux d'une tâche au fur et à mesure de
// leur conversion. Chaque fichier est supprimé dès son envoi ; un envoi
// interrompu (Close sans Complete) annule la tâche.
type Stream struct {
	m         *Manager
	j         *Job
	cur       *Track
	completed bool
	closed    bool
	Name      string // nom de l'archive (ou du WAV si Single)
	Single    bool   // un seul morceau : WAV direct plutôt qu'un zip
}

// OpenStream réserve l'envoi d'une tâche (un seul navigateur à la fois).
func (m *Manager) OpenStream(userID int64, admin bool, id string) (*Stream, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, err := m.ownedLocked(userID, admin, id)
	if err != nil {
		return nil, err
	}
	switch {
	case j.state == JobDone || j.state == JobFailed || j.state == JobCancelled:
		return nil, newErr(410, "Ce téléchargement est terminé : les fichiers ne sont pas conservés sur le serveur, relancez-le si besoin")
	case j.claimed:
		return nil, newErr(409, "Le téléchargement est déjà en cours (dans un autre onglet ou un autre appareil)")
	}
	j.claimed, j.waitingSince, j.lastSeen = true, time.Time{}, m.now()
	m.notifyLocked(j)
	st := &Stream{m: m, j: j, Single: len(j.tracks) == 1, Name: validate.FileName(j.title, 100) + ".zip"}
	if st.Single {
		st.Name = ""
	}
	return st, nil
}

// ErrStreamAborted : tâche annulée ou client parti pendant l'attente.
var ErrStreamAborted = errors.New("envoi interrompu")

// Next attend le prochain morceau converti. io.EOF : plus aucun morceau.
func (s *Stream) Next(ctx context.Context) (File, error) {
	s.release()
	select {
	case t, ok := <-s.j.handoff:
		// Une annulation ferme aussi le canal : ce n'est pas une fin normale.
		if s.j.ctx.Err() != nil {
			return File{}, ErrStreamAborted
		}
		if !ok {
			return File{}, io.EOF
		}
		s.m.mu.Lock()
		t.State, t.Progress = TrackSending, 0
		s.m.notifyLocked(s.j)
		s.m.mu.Unlock()
		s.cur = t
		if s.Single {
			s.Name = t.FileName
		}
		return File{Path: t.path, Name: t.FileName, Size: t.Size}, nil
	case <-ctx.Done():
		return File{}, ErrStreamAborted
	case <-s.j.ctx.Done():
		return File{}, ErrStreamAborted
	}
}

// Progress signale l'avancement de l'envoi du morceau courant (octets).
func (s *Stream) Progress(sent int64) {
	if s.cur != nil && s.cur.Size > 0 {
		s.m.progress(s.j, s.cur)(float64(sent) / float64(s.cur.Size))
	}
}

// Sent marque le morceau courant comme envoyé et le supprime du disque.
func (s *Stream) Sent() {
	t := s.cur
	if t == nil {
		return
	}
	s.cur = nil
	_ = os.Remove(t.path)
	s.m.mu.Lock()
	t.State, t.Progress, t.path = TrackDone, 1, ""
	s.m.notifyLocked(s.j)
	s.m.mu.Unlock()
}

// release supprime un morceau pris mais pas envoyé.
func (s *Stream) release() {
	if s.cur != nil {
		_ = os.Remove(s.cur.path)
		s.cur = nil
	}
}

// Failures renvoie les morceaux en erreur (après io.EOF de Next).
func (s *Stream) Failures() []Track {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	var out []Track
	for _, t := range s.j.tracks {
		if t.State == TrackError {
			out = append(out, *t)
		}
	}
	return out
}

// Complete indique que tout a été envoyé.
func (s *Stream) Complete() { s.completed = true }

// Close termine l'envoi. Sans Complete, la tâche est annulée.
func (s *Stream) Close() {
	if s.closed {
		return
	}
	s.closed = true
	s.release()
	s.m.mu.Lock()
	if !s.completed {
		log.Printf("tâche %s : envoi interrompu, annulation", s.j.id[:8])
		s.m.cancelLocked(s.j)
	}
	s.m.mu.Unlock()
	close(s.j.streamDone)
}

// Cancel annule une tâche (en attente ou en cours) ou oublie son
// récapitulatif si elle est terminée.
func (m *Manager) Cancel(userID int64, admin bool, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, err := m.ownedLocked(userID, admin, id)
	if err != nil {
		return err
	}
	m.cancelLocked(j)
	return nil
}

func (m *Manager) cancelLocked(j *Job) {
	switch j.state {
	case JobQueued:
		for i, p := range m.pending {
			if p == j {
				m.pending = append(m.pending[:i], m.pending[i+1:]...)
				break
			}
		}
		j.cancel()
		j.state = JobCancelled
		j.finishedAt = m.now()
		for _, t := range j.tracks {
			t.State = TrackSkipped
		}
		m.removeLocked(j)
		m.notifyLocked(j)
		for _, p := range m.pending {
			m.notifyLocked(p)
		}
	case JobRunning:
		j.discard = true
		j.cancel() // process() termine, supprime les fichiers et notifie
	default:
		j.cancel()
		m.removeLocked(j)
		j.state = JobCancelled
		m.notifyLocked(j)
	}
}

// ---------------------------------------------------------------- entretien

// Sweep : fichiers expirés, tâches abandonnées, analyses périmées, dossiers
// orphelins. Appelé régulièrement par Janitor.
func (m *Manager) Sweep() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for _, j := range m.jobs {
		switch j.state {
		case JobQueued, JobRunning:
			if j.claimed || m.cfg.AbandonAfter <= 0 {
				continue // un navigateur reçoit les fichiers
			}
			switch {
			case now.Sub(j.lastSeen) > m.cfg.AbandonAfter:
				log.Printf("tâche %s abandonnée (plus suivie depuis %s) : annulation", j.id[:8], now.Sub(j.lastSeen).Round(time.Second))
				m.cancelLocked(j)
			case !j.waitingSince.IsZero() && now.Sub(j.waitingSince) > m.cfg.AbandonAfter:
				log.Printf("tâche %s : téléchargement jamais lancé par le navigateur, annulation", j.id[:8])
				m.cancelLocked(j)
			}
		default:
			if now.Sub(j.finishedAt) > m.cfg.TTL {
				m.removeLocked(j)
				m.notifyLocked(j)
			}
		}
	}
	for id, ins := range m.inspections {
		if now.Sub(ins.created) > m.cfg.InspectionTTL {
			delete(m.inspections, id)
		}
	}
	entries, err := os.ReadDir(m.cfg.WorkDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if idPattern.MatchString(e.Name()) && m.jobs[e.Name()] == nil {
			_ = os.RemoveAll(filepath.Join(m.cfg.WorkDir, e.Name()))
		}
	}
}

// Janitor appelle Sweep chaque minute jusqu'à l'annulation de ctx.
func (m *Manager) Janitor(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Sweep()
		}
	}
}

// PurgeWorkDir vide le dossier de travail au démarrage (uniquement les
// dossiers de tâches reconnaissables : jamais d'autres fichiers).
func PurgeWorkDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && idPattern.MatchString(e.Name()) {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close annule toutes les tâches (arrêt du service).
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, j := range m.jobs {
		j.cancel()
	}
}

// Stats : état pour /api/health (admins).
type Stats struct {
	Running     bool       `json:"running"`
	Queued      int        `json:"queued"`
	Jobs        int        `json:"jobs"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
}

func (m *Manager) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Stats{Running: m.running != nil, Queued: len(m.pending), Jobs: len(m.jobs)}
	if !m.lastSuccess.IsZero() {
		t := m.lastSuccess
		s.LastSuccess = &t
	}
	return s
}

// ---------------------------------------------------------------- utilitaires

func hostOf(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Hostname()
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return strings.Replace(fmt.Sprintf("%.1f Go", float64(n)/(1<<30)), ".", ",", 1)
	case n >= 1<<20:
		return fmt.Sprintf("%d Mo", n>>20)
	default:
		return fmt.Sprintf("%d Ko", n>>10)
	}
}
