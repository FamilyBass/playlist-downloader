package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"playlist-downloader/internal/downloader"
	"playlist-downloader/internal/downloader/downloadertest"
)

const alice, bob, carol = 1, 2, 3

type harness struct {
	t     *testing.T
	m     *Manager
	tool  *downloadertest.Tool
	clock atomic.Int64
	audit []string
}

func newHarness(t *testing.T, tune func(*Config)) *harness {
	t.Helper()
	cfg := Config{
		WorkDir:          t.TempDir(),
		MaxTracks:        50,
		MaxTrackDuration: 20 * time.Minute,
		MaxJobBytes:      2 << 30,
		MinFreeBytes:     0,
		MaxQueued:        2,
		TTL:              30 * time.Minute,
		AbandonAfter:     10 * time.Minute,
	}
	if tune != nil {
		tune(&cfg)
	}
	h := &harness{t: t, tool: &downloadertest.Tool{Inspection: downloadertest.Playlist(3, 180)}}
	h.clock.Store(time.Date(2026, 6, 1, 20, 0, 0, 0, time.UTC).UnixNano())
	h.m = New(cfg, h.tool, func(uid int64, host string, n int) {
		h.audit = append(h.audit, host)
	})
	h.m.now = func() time.Time { return time.Unix(0, h.clock.Load()).UTC() }
	h.m.freeSpace = func(string) (uint64, error) { return 100 << 30, nil }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { h.m.Close(); cancel() })
	go h.m.Run(ctx)
	return h
}

func (h *harness) advance(d time.Duration) { h.clock.Add(int64(d)) }

func (h *harness) inspect(user int64) *InspectionView {
	h.t.Helper()
	v, err := h.m.Inspect(context.Background(), user, "https://www.youtube.com/playlist?list=PL1")
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (h *harness) create(user int64, items ...int) *View {
	h.t.Helper()
	ins := h.inspect(user)
	v, err := h.m.Create(user, ins.ID, items, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

// wait attend que la tâche vérifie cond (ou disparaisse si cond est nil).
func (h *harness) wait(user int64, id string, cond func(*View) bool) *View {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		v, ch, err := h.m.Watch(user, false, id)
		if err != nil {
			if cond == nil {
				return nil
			}
			h.t.Fatalf("tâche disparue : %v", err)
		}
		if cond != nil && cond(v) {
			return v
		}
		select {
		case <-ch:
		case <-time.After(100 * time.Millisecond):
		}
	}
	h.t.Fatalf("délai dépassé en attendant la tâche %s", id)
	return nil
}

func finished(v *View) bool { return v.Finished() }

func status(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func TestFullJob(t *testing.T) {
	h := newHarness(t, nil)
	v := h.create(alice, 3, 1)
	if v.State != JobQueued && v.State != JobRunning {
		t.Fatalf("état initial : %s", v.State)
	}
	v = h.wait(alice, v.ID, finished)
	if v.State != JobDone || v.Done != 2 || v.Failed != 0 || v.TotalSize != 2000 || v.ExpiresAt == nil {
		t.Fatalf("tâche : %+v", v)
	}
	if v.Tracks[0].Index != 1 || v.Tracks[1].Index != 3 {
		t.Fatal("les morceaux suivent l'ordre de la playlist")
	}
	if got := v.Tracks[0].FileName; got != "01 - Artiste - Titre 1.wav" {
		t.Fatalf("nom de fichier : %q", got)
	}
	f, err := h.m.TrackFile(alice, false, v.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(f.Path); err != nil || st.Size() != 1000 {
		t.Fatalf("WAV : %v", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(f.Path, ".wav") + ".src.webm"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("le fichier source doit être supprimé après conversion")
	}
	files, zipName, err := h.m.ZipFiles(alice, false, v.ID)
	if err != nil || len(files) != 2 || zipName != "Ma playlist.zip" {
		t.Fatalf("zip : %v %q %v", files, zipName, err)
	}
	if len(h.audit) != 1 || h.audit[0] != "www.youtube.com" {
		t.Fatalf("journal : %v", h.audit)
	}
	if s := h.m.Stats(); s.LastSuccess == nil {
		t.Fatal("dernier succès enregistré")
	}
}

func TestOwnership(t *testing.T) {
	h := newHarness(t, nil)
	v := h.wait(alice, h.create(alice, 1).ID, finished)

	if _, err := h.m.Get(bob, false, v.ID); err != ErrNotFound {
		t.Fatalf("un autre utilisateur ne voit pas la tâche : %v", err)
	}
	if _, err := h.m.TrackFile(bob, false, v.ID, 1); err != ErrNotFound {
		t.Fatalf("un autre utilisateur ne lit pas les fichiers : %v", err)
	}
	if _, _, err := h.m.ZipFiles(bob, false, v.ID); err != ErrNotFound {
		t.Fatalf("ni l'archive : %v", err)
	}
	if err := h.m.Cancel(bob, false, v.ID); err != ErrNotFound {
		t.Fatalf("ni l'annulation : %v", err)
	}
	if _, err := h.m.TrackFile(bob, true, v.ID, 1); err != nil {
		t.Fatalf("un admin peut lire : %v", err)
	}
	if len(h.m.List(bob)) != 0 || len(h.m.List(alice)) != 1 {
		t.Fatal("List ne renvoie que ses propres tâches")
	}
	// L'analyse d'Alice n'est pas utilisable par Bob.
	ins := h.inspect(alice)
	if _, err := h.m.Create(bob, ins.ID, []int{1}, ""); status(err) != 404 {
		t.Fatalf("analyse d'autrui : %v", err)
	}
}

func TestInspectValidation(t *testing.T) {
	h := newHarness(t, nil)
	for _, u := range []string{"http://www.youtube.com/watch?v=x", "https://evil.tld/", "file:///etc/passwd", ""} {
		if _, err := h.m.Inspect(context.Background(), alice, u); status(err) != 400 {
			t.Errorf("%q : attendu 400, reçu %v", u, err)
		}
	}
	if h.tool.Inspected() != 0 {
		t.Fatal("yt-dlp ne doit jamais être appelé avec une URL refusée")
	}
	h.tool.InspectErr = &downloader.UserError{Msg: "Vidéo privée", Detail: "ERROR: ..."}
	if _, err := h.m.Inspect(context.Background(), alice, "https://youtu.be/dQw4w9WgXcQ"); status(err) != 422 || err.Error() != "Vidéo privée" {
		t.Fatalf("erreur présentable : %v", err)
	}
}

func TestInvalidSelections(t *testing.T) {
	h := newHarness(t, nil)
	h.tool.Inspection.Entries[1].Duration = 25 * 60 // > 20 min
	h.tool.Inspection.Entries[2].Unavailable = "vidéo privée ou supprimée"
	ins := h.inspect(alice)
	if !strings.HasPrefix(ins.Tracks[1].Unavailable, "trop long") {
		t.Fatalf("morceau trop long signalé : %+v", ins.Tracks[1])
	}
	cases := map[string][]int{
		"vide":         {},
		"inconnu":      {9},
		"doublon":      {1, 1},
		"trop long":    {2},
		"indisponible": {3},
	}
	for name, items := range cases {
		if _, err := h.m.Create(alice, ins.ID, items, ""); status(err) != 400 {
			t.Errorf("%s : attendu 400, reçu %v", name, err)
		}
	}
	if _, err := h.m.Create(alice, ins.ID, []int{1}, "mp3"); status(err) != 400 {
		t.Error("format inconnu refusé")
	}
}

func TestQueueLimits(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxQueued = 1 })
	h.tool.Block = make(chan struct{})
	h.tool.Started = make(chan string, 10)
	a := h.create(alice, 1)
	<-h.tool.Started // tâche d'Alice en cours

	ins := h.inspect(alice)
	if _, err := h.m.Create(alice, ins.ID, []int{2}, ""); status(err) != 409 {
		t.Fatalf("une seule tâche active par utilisateur : %v", err)
	}
	b := h.create(bob, 1)
	if b.State != JobQueued || b.QueuePosition != 2 {
		t.Fatalf("Bob en file d'attente, position 2 : %+v", b)
	}
	ins = h.inspect(carol)
	if _, err := h.m.Create(carol, ins.ID, []int{1}, ""); status(err) != 503 {
		t.Fatalf("file pleine : %v", err)
	}
	close(h.tool.Block)
	h.wait(alice, a.ID, finished)
	h.wait(bob, b.ID, finished)
}

func TestCancelRunningAndQueued(t *testing.T) {
	h := newHarness(t, nil)
	h.tool.Block = make(chan struct{})
	h.tool.Started = make(chan string, 10)
	a := h.create(alice, 1, 2)
	<-h.tool.Started
	b := h.create(bob, 1)

	if err := h.m.Cancel(bob, false, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.Get(bob, false, b.ID); err != ErrNotFound {
		t.Fatal("tâche en attente annulée et oubliée")
	}

	if err := h.m.Cancel(alice, false, a.ID); err != nil {
		t.Fatal(err)
	}
	h.wait(alice, a.ID, nil)
	if _, err := os.Stat(filepath.Join(h.m.cfg.WorkDir, a.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("les fichiers d'une tâche annulée sont supprimés")
	}
	if got := len(h.tool.Fetched()); got != 1 {
		t.Fatalf("aucun morceau traité après l'annulation (%d)", got)
	}
}

func TestPartialAndTotalFailure(t *testing.T) {
	h := newHarness(t, nil)
	h.tool.FailFetch = map[string]error{
		h.tool.Inspection.Entries[1].URL: &downloader.UserError{Msg: "Vidéo privée"},
	}
	v := h.wait(alice, h.create(alice, 1, 2, 3).ID, finished)
	if v.State != JobDone || v.Done != 2 || v.Failed != 1 || v.Tracks[1].Error != "Vidéo privée" {
		t.Fatalf("échec partiel : %+v", v)
	}

	h.tool.FailFetch[h.tool.Inspection.Entries[0].URL] = errors.New("boom")
	v = h.wait(bob, h.create(bob, 1, 2).ID, finished)
	if v.State != JobFailed || v.Done != 0 || v.Tracks[0].Error != "erreur inattendue" {
		t.Fatalf("échec total : %+v", v)
	}
	if _, _, err := h.m.ZipFiles(bob, false, v.ID); status(err) != 409 {
		t.Fatal("pas d'archive sans fichier")
	}
}

func TestSizeLimits(t *testing.T) {
	// 180 s en WAV 16 bits/44,1 kHz ≈ 31,8 Mo par morceau.
	h := newHarness(t, func(c *Config) { c.MaxJobBytes = 50 << 20 })
	ins := h.inspect(alice)
	if _, err := h.m.Create(alice, ins.ID, []int{1, 2}, ""); status(err) != 413 {
		t.Fatalf("estimation trop grosse : %v", err)
	}
	// Estimation correcte mais fichiers réels plus gros que prévu (40 Mo chacun).
	h2 := newHarness(t, func(c *Config) { c.MaxJobBytes = 70 << 20 })
	h2.tool.Size = 40 << 20
	v := h2.wait(alice, h2.create(alice, 1, 2).ID, finished)
	if v.Done != 1 || v.Tracks[1].Error != "Taille maximale du téléchargement atteinte" {
		t.Fatalf("limite réelle : %+v", v)
	}
}

func TestDiskSpace(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MinFreeBytes = 1 << 30 })
	h.m.freeSpace = func(string) (uint64, error) { return 1 << 30, nil }
	ins := h.inspect(alice)
	if _, err := h.m.Create(alice, ins.ID, []int{1}, ""); status(err) != 507 {
		t.Fatalf("espace insuffisant : %v", err)
	}
}

func TestTTLExpiry(t *testing.T) {
	h := newHarness(t, nil)
	v := h.wait(alice, h.create(alice, 1).ID, finished)
	h.advance(29 * time.Minute)
	h.m.Sweep()
	if _, err := h.m.Get(alice, false, v.ID); err != nil {
		t.Fatal("encore disponible avant expiration")
	}
	h.advance(2 * time.Minute)
	h.m.Sweep()
	if _, err := h.m.Get(alice, false, v.ID); err != ErrNotFound {
		t.Fatal("expirée après le TTL")
	}
	if _, err := os.Stat(filepath.Join(h.m.cfg.WorkDir, v.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("fichiers supprimés à l'expiration")
	}
}

func TestAbandonedJobIsCancelled(t *testing.T) {
	h := newHarness(t, nil)
	h.tool.Block = make(chan struct{})
	h.tool.Started = make(chan string, 10)
	v := h.create(alice, 1)
	<-h.tool.Started
	h.advance(5 * time.Minute)
	h.m.Sweep()
	if _, err := h.m.Get(alice, false, v.ID); err != nil { // Get renouvelle aussi le suivi
		t.Fatal("pas encore abandonnée")
	}
	h.advance(11 * time.Minute)
	h.m.Sweep()
	h.wait(alice, v.ID, nil)
}

func TestSweepRemovesOrphansAndInspections(t *testing.T) {
	h := newHarness(t, nil)
	orphan := filepath.Join(h.m.cfg.WorkDir, strings.Repeat("a", 32))
	keep := filepath.Join(h.m.cfg.WorkDir, "a-garder")
	os.MkdirAll(orphan, 0o700)
	os.MkdirAll(keep, 0o700)
	ins := h.inspect(alice)
	h.advance(31 * time.Minute)
	h.m.Sweep()
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dossier orphelin supprimé")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("les autres dossiers ne sont jamais touchés")
	}
	if _, err := h.m.Create(alice, ins.ID, []int{1}, ""); status(err) != 404 {
		t.Fatal("analyse expirée")
	}
}

func TestPurgeWorkDir(t *testing.T) {
	dir := t.TempDir()
	job := filepath.Join(dir, strings.Repeat("0", 32))
	os.MkdirAll(job, 0o700)
	os.WriteFile(filepath.Join(job, "01.wav"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "important.txt"), []byte("x"), 0o600)
	if err := PurgeWorkDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(job); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dossier de tâche purgé")
	}
	if _, err := os.Stat(filepath.Join(dir, "important.txt")); err != nil {
		t.Fatal("fichier étranger conservé")
	}
}

func TestInspectionsBoundedPerUser(t *testing.T) {
	h := newHarness(t, nil)
	first := h.inspect(alice)
	for i := 0; i < 3; i++ {
		h.advance(time.Second)
		h.inspect(alice)
	}
	if _, err := h.m.Create(alice, first.ID, []int{1}, ""); status(err) != 404 {
		t.Fatal("seules les 3 dernières analyses sont gardées")
	}
}
