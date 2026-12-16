package downloader

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Exec : implémentation réelle (processus yt-dlp et ffmpeg). Jamais de shell :
// arguments séparés, "--" avant toute URL, configuration utilisateur ignorée.
type Exec struct {
	YtDlp      string
	Ffmpeg     string
	Cookies    string // --cookies (optionnel)
	JSRuntimes string // --js-runtimes (optionnel)
	CacheDir   string // --cache-dir (optionnel)

	InspectTimeout time.Duration
	FetchTimeout   time.Duration
	ConvertTimeout time.Duration
}

const (
	maxInspectOutput = 32 << 20 // JSON d'une grosse playlist
	stderrTail       = 8 << 10
)

func (x *Exec) timeout(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// ytdlpBase : options communes, aucune ne vient du client.
func (x *Exec) ytdlpBase() []string {
	args := []string{
		"--ignore-config",
		"--no-exec",
		"--encoding", "utf-8",
		"--socket-timeout", "30",
		"--retries", "3",
		"--no-mtime",
	}
	if x.CacheDir != "" {
		args = append(args, "--cache-dir", x.CacheDir)
	} else {
		args = append(args, "--no-cache-dir")
	}
	if x.Cookies != "" {
		args = append(args, "--cookies", x.Cookies)
	}
	if x.JSRuntimes != "" {
		args = append(args, "--js-runtimes", x.JSRuntimes)
	}
	return args
}

// InspectArgs : liste des morceaux sans rien télécharger.
func (x *Exec) InspectArgs(url string, maxEntries int) []string {
	args := append(x.ytdlpBase(), "--flat-playlist", "-J")
	if maxEntries > 0 {
		// Un morceau de plus que la limite, pour savoir si la playlist est tronquée.
		args = append(args, "--playlist-end", strconv.Itoa(maxEntries+1))
	}
	return append(args, "--", url)
}

// FetchArgs : meilleure piste audio d'un seul morceau.
func (x *Exec) FetchArgs(url, dir, base string, maxDuration time.Duration) []string {
	// "%" a un sens dans les modèles de sortie de yt-dlp : on l'échappe dans le chemin.
	prefix := strings.ReplaceAll(filepath.Join(dir, base), "%", "%%")
	return append(x.ytdlpBase(),
		"--no-playlist",
		"-f", "bestaudio/best",
		"--match-filter", fmt.Sprintf("!is_live & duration <=? %d", int(maxDuration.Seconds())),
		"--max-filesize", "500M",
		"--quiet", "--no-warnings",
		"--progress", "--newline",
		"--progress-template", "download:PROG %(progress.downloaded_bytes)s %(progress.total_bytes)s %(progress.total_bytes_estimate)s",
		"--print", "after_move:FILE %(filepath)s",
		"--print", "after_move:META %(.{title,track,track_number,artist,artists,creator,uploader,channel,album,genre,genres,release_year,release_date,upload_date,duration,webpage_url})j",
		// Pochette : image du morceau, convertie ensuite par ffmpeg (CoverArgs).
		"--write-thumbnail",
		"-o", prefix+".src.%(ext)s",
		"-o", "thumbnail:"+prefix+".cover.%(ext)s",
		"--", url,
	)
}

// ConvertArgs : conversion en WAV PCM stéréo, un seul thread (Pi 3 partagé).
// Les étiquettes deviennent des champs RIFF INFO (INAM, IART, IPRD, IGNR,
// ICRD, IPRT, ICMT), lus notamment par l'Explorateur Windows ; l'étiquette
// ID3 pour les logiciels de DJ est ajoutée ensuite (AppendID3).
func (x *Exec) ConvertArgs(src, dst string, f Format, m Meta) []string {
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error", "-nostats",
		"-y",
		"-i", "file:" + src,
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-map_metadata", "-1",
	}
	for _, kv := range [][2]string{
		{"title", m.Title}, {"artist", m.Artist}, {"album", m.Album}, {"genre", m.Genre},
		{"date", m.Year}, {"track", m.Track}, {"comment", m.Comment},
	} {
		if v := oneLine(kv[1]); v != "" {
			args = append(args, "-metadata", kv[0]+"="+v)
		}
	}
	return append(args,
		"-ac", "2",
		"-ar", strconv.Itoa(f.SampleRate),
		"-c:a", f.Codec,
		"-threads", "1",
		"-progress", "pipe:1",
		"-f", "wav",
		"file:"+dst,
	)
}

// CoverArgs : pochette en JPEG de 600 px au plus (ID3), quel que soit le
// format d'origine (WebP sur YouTube, JPEG ou PNG sur SoundCloud).
func (x *Exec) CoverArgs(src, dst string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-loglevel", "error", "-nostats",
		"-y",
		"-i", "file:" + src,
		"-map", "0:v:0", "-frames:v", "1",
		"-vf", "scale=w='min(600,iw)':h='min(600,ih)':force_original_aspect_ratio=decrease",
		"-q:v", "3",
		"-threads", "1",
		"-f", "mjpeg",
		"file:" + dst,
	}
}

// maxCoverBytes : pochette plus grosse ignorée (elle irait dans chaque WAV).
const maxCoverBytes = 1 << 20

// cover convertit la pochette téléchargée en JPEG et renvoie ses octets (nil
// si absente ou inutilisable : le WAV est alors produit sans pochette).
func (x *Exec) cover(ctx context.Context, src string) []byte {
	if src == "" {
		return nil
	}
	defer os.Remove(src)
	dst := src + ".jpg"
	defer os.Remove(dst)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := run(ctx, x.Ffmpeg, x.CoverArgs(src, dst), func(r io.Reader) error {
		_, err := io.Copy(io.Discard, r)
		return err
	}); err != nil {
		return nil
	}
	b, err := os.ReadFile(dst)
	if err != nil || len(b) < 4 || len(b) > maxCoverBytes || b[0] != 0xFF || b[1] != 0xD8 {
		return nil
	}
	return b
}

// findCover renvoie la pochette écrite par yt-dlp pour ce morceau (vide si aucune).
func findCover(dir, base string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(n, base+".cover.") && !strings.HasSuffix(n, ".part") && !strings.HasSuffix(n, ".jpg.jpg") {
			return filepath.Join(dir, n)
		}
	}
	return ""
}

func (x *Exec) Inspect(ctx context.Context, url string, maxEntries int) (*Inspection, error) {
	ctx, cancel := context.WithTimeout(ctx, x.timeout(x.InspectTimeout, 2*time.Minute))
	defer cancel()
	var out bytes.Buffer
	stderr, err := run(ctx, x.YtDlp, x.InspectArgs(url, maxEntries), func(r io.Reader) error {
		n, err := io.Copy(&out, io.LimitReader(r, maxInspectOutput+1))
		if err == nil && n > maxInspectOutput {
			return errors.New("sortie trop volumineuse")
		}
		return err
	})
	if err != nil {
		return nil, classify(ctx, err, stderr)
	}
	ins, err := ParseInspection(out.Bytes(), url, maxEntries)
	if err != nil {
		return nil, &UserError{Msg: "Analyse impossible : réponse inattendue de yt-dlp", Detail: err.Error()}
	}
	return ins, nil
}

func (x *Exec) Fetch(ctx context.Context, url, dir, base string, maxDuration time.Duration, progress func(float64)) (Fetched, error) {
	ctx, cancel := context.WithTimeout(ctx, x.timeout(x.FetchTimeout, 20*time.Minute))
	defer cancel()
	var file string
	var info Fetched
	var other []string
	stderr, err := run(ctx, x.YtDlp, x.FetchArgs(url, dir, base, maxDuration), func(r io.Reader) error {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 64<<10)
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "PROG "):
				if p, ok := ParseProgress(line); ok && progress != nil {
					progress(p)
				}
			case strings.HasPrefix(line, "FILE "):
				file = strings.TrimSpace(strings.TrimPrefix(line, "FILE "))
			case strings.HasPrefix(line, "META "):
				info.Meta, info.Duration = ParseMeta([]byte(strings.TrimPrefix(line, "META ")))
			default:
				if len(other) < 20 {
					other = append(other, line)
				}
			}
		}
		return sc.Err()
	})
	if err != nil {
		return Fetched{}, classify(ctx, err, stderr)
	}
	if file == "" {
		// yt-dlp a terminé sans fichier : filtre de durée, direct ou taille max.
		return Fetched{}, &UserError{
			Msg:    "Morceau ignoré : trop long, en direct ou trop volumineux",
			Detail: strings.Join(other, " | ") + " " + stderr,
		}
	}
	// Le fichier doit être dans le dossier de la tâche (yt-dlp renvoie un
	// chemin absolu, le dossier de travail peut être relatif).
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return Fetched{}, err
	}
	absFile, err := filepath.Abs(file)
	if err != nil {
		return Fetched{}, err
	}
	rel, err := filepath.Rel(absDir, absFile)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return Fetched{}, &UserError{Msg: "Échec du téléchargement", Detail: "chemin inattendu : " + file}
	}
	if st, err := os.Stat(file); err != nil || !st.Mode().IsRegular() {
		return Fetched{}, &UserError{Msg: "Échec du téléchargement", Detail: "fichier absent : " + file}
	}
	if progress != nil {
		progress(1)
	}
	info.Path = file
	info.Meta.Cover = findCover(dir, base)
	return info, nil
}

func (x *Exec) Convert(ctx context.Context, src, dst string, f Format, m Meta, duration float64, progress func(float64)) error {
	ctx, cancel := context.WithTimeout(ctx, x.timeout(x.ConvertTimeout, 20*time.Minute))
	defer cancel()
	stderr, err := run(ctx, x.Ffmpeg, x.ConvertArgs(src, dst, f, m), func(r io.Reader) error {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), "=")
			if !ok || k != "out_time_us" || duration <= 0 || progress == nil {
				continue
			}
			if us, err := strconv.ParseFloat(v, 64); err == nil && us > 0 {
				progress(min(us/1e6/duration, 1))
			}
		}
		return sc.Err()
	})
	if err != nil {
		_ = os.Remove(dst)
		if ctx.Err() != nil {
			return classify(ctx, err, stderr)
		}
		return &UserError{Msg: "Échec de la conversion en WAV", Detail: err.Error() + " : " + stderr}
	}
	if err := AppendID3(dst, m, x.cover(ctx, m.Cover)); err != nil {
		// Le WAV reste utilisable (étiquettes RIFF INFO déjà écrites).
		log.Printf("étiquette ID3 de %s : %v", filepath.Base(dst), err)
	}
	return nil
}

// Version renvoie la première ligne de `<bin> <flag>` (vide si absent).
func Version(ctx context.Context, bin, flag string) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, flag).Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(line)
}

// ParseProgress lit "PROG <téléchargés> <total> <estimation>" ("NA" si inconnu).
func ParseProgress(line string) (float64, bool) {
	f := strings.Fields(line)
	if len(f) != 4 || f[0] != "PROG" {
		return 0, false
	}
	done, err := strconv.ParseFloat(f[1], 64)
	if err != nil {
		return 0, false
	}
	for _, t := range f[2:] {
		if total, err := strconv.ParseFloat(t, 64); err == nil && total > 0 {
			return min(done/total, 1), true
		}
	}
	return 0, false
}

// tailBuffer garde les derniers octets écrits (stderr borné).
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// run exécute bin args sans shell ; stdout est lu par read, stderr est borné.
// En cas d'annulation, tout le groupe de processus est tué.
func run(ctx context.Context, bin string, args []string, read func(io.Reader) error) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	stderr := &tailBuffer{max: stderrTail}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", &UserError{Msg: "Outil indisponible sur le serveur (" + filepath.Base(bin) + ")", Detail: err.Error()}
	}
	readErr := read(stdout)
	if readErr != nil {
		// Lecture interrompue : on vide le reste pour ne pas bloquer le processus.
		_, _ = io.Copy(io.Discard, stdout)
	}
	err = cmd.Wait()
	if err == nil && readErr != nil {
		err = readErr
	}
	if err != nil {
		log.Printf("%s : %v ; stderr : %s", filepath.Base(bin), err, strings.TrimSpace(stderr.String()))
	}
	return stderr.String(), err
}
