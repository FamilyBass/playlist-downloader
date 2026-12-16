// Package handlers expose l'API JSON (/api/...), le flux de progression (SSE),
// l'envoi des WAV au fil de la conversion (WAV seul ou zip en streaming) et
// sert le frontend.
package handlers

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"playlist-downloader/internal/auth"
	"playlist-downloader/internal/downloader"
	"playlist-downloader/internal/jobs"
	"playlist-downloader/internal/ratelimit"
)

// Limites de débit (par fenêtre fixe).
type RateLimits struct {
	InspectPerUser int           // analyses par utilisateur...
	InspectPerIP   int           // ...et par IP...
	InspectWindow  time.Duration // ...sur cette fenêtre
	JobsPerUser    int           // lancements par utilisateur...
	JobsWindow     time.Duration // ...sur cette fenêtre
}

var DefaultRateLimits = RateLimits{
	InspectPerUser: 30, InspectPerIP: 60, InspectWindow: 10 * time.Minute,
	JobsPerUser: 20, JobsWindow: time.Hour,
}

// Tools décrit les outils externes (pour /api/health).
type Tools struct {
	YtDlp  string `json:"ytdlp"`
	Ffmpeg string `json:"ffmpeg"`
}

func (t Tools) OK() bool { return t.YtDlp != "" && t.Ffmpeg != "" }

type Options struct {
	Jobs          *jobs.Manager
	Guard         *auth.Guard
	AllowedOrigin string // vide = même hôte
	LoginURL      string
	Version       string
	WorkDir       string
	MaxTracks     int
	MaxTrackMin   int
	AbandonMin    int
	Tools         func() Tools
	Static        fs.FS // nil dans les tests
	RateLimits    *RateLimits
	SSEHeartbeat  time.Duration
}

type server struct {
	Options
	inspectUser, inspectIP, jobsUser *ratelimit.Counter
}

// New assemble l'API et le frontend.
func New(o Options) http.Handler {
	rl := DefaultRateLimits
	if o.RateLimits != nil {
		rl = *o.RateLimits
	}
	if o.SSEHeartbeat <= 0 {
		o.SSEHeartbeat = 15 * time.Second
	}
	if o.Tools == nil {
		o.Tools = func() Tools { return Tools{} }
	}
	s := &server{
		Options:     o,
		inspectUser: ratelimit.New(rl.InspectPerUser, rl.InspectWindow),
		inspectIP:   ratelimit.New(rl.InspectPerIP, rl.InspectWindow),
		jobsUser:    ratelimit.New(rl.JobsPerUser, rl.JobsWindow),
	}

	csrf := auth.SameOrigin(o.AllowedOrigin)
	protect := func(h http.HandlerFunc) http.Handler { return csrf(o.Guard.Require(h)) }

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/config", s.config)
	mux.Handle("GET /api/session", protect(s.session))
	mux.Handle("POST /api/inspect", protect(s.inspect))
	mux.Handle("GET /api/jobs", protect(s.listJobs))
	mux.Handle("POST /api/jobs", protect(s.createJob))
	mux.Handle("GET /api/jobs/{id}", protect(s.getJob))
	mux.Handle("DELETE /api/jobs/{id}", protect(s.deleteJob))
	mux.Handle("GET /api/jobs/{id}/events", protect(s.events))
	mux.Handle("GET /api/jobs/{id}/download", protect(s.download))
	if o.Static != nil {
		mux.Handle("/", SPA(o.Static))
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, 404, "route inconnue") })
	}
	return securityHeaders(mux)
}

// CSP : les miniatures viennent des CDN d'images de YouTube et SoundCloud.
const csp = "default-src 'self'; " +
	"img-src 'self' data: https://i.ytimg.com https://*.ytimg.com https://*.sndcdn.com https://lh3.googleusercontent.com; " +
	"style-src 'self'; script-src 'self'; connect-src 'self'; object-src 'none'; " +
	"base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", csp)
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- utilitaires

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return false
	}
	return true
}

// fail traduit une erreur métier en réponse HTTP.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	var je *jobs.Error
	switch {
	case errors.As(err, &je):
		writeErr(w, je.Status, je.Msg)
	case errors.Is(err, context.Canceled) && r.Context().Err() != nil:
		// Client parti : personne pour lire la réponse.
	default:
		log.Printf("%s %s : %v", r.Method, r.URL.Path, err)
		writeErr(w, http.StatusInternalServerError, "erreur interne")
	}
}

func limited(w http.ResponseWriter, c *ratelimit.Counter, key string) bool {
	ok, retry := c.Hit(key)
	if ok {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
	writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("Trop de demandes : réessayez dans %d min", int(retry.Minutes())+1))
	return true
}

func userKey(u *auth.User) string { return "u" + strconv.FormatInt(u.ID, 10) }

// ---------------------------------------------------------------- routes publiques

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	tools := s.Tools()
	out := map[string]any{"status": "ok", "tools_ok": tools.OK()}
	// Détails réservés aux admins (sans cookie : pas d'appel à Family Planning).
	if u := s.Guard.Optional(r); u.IsAdmin() {
		out["version"] = s.Version
		out["tools"] = tools
		out["jobs"] = s.Jobs.Stats()
		if free, err := jobs.FreeSpace(s.WorkDir); err == nil {
			out["free_bytes"] = free
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) config(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"login_url":         s.LoginURL,
		"max_tracks":        s.MaxTracks,
		"max_track_minutes": s.MaxTrackMin,
		"abandon_minutes":   s.AbandonMin,
		"formats":           downloader.Formats(),
	})
}

// ---------------------------------------------------------------- routes protégées

func (s *server) session(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"id": u.ID, "pseudo": u.Pseudo, "role": u.Role})
}

func (s *server) inspect(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if limited(w, s.inspectUser, userKey(u)) || limited(w, s.inspectIP, ratelimit.ClientIP(r)) {
		return
	}
	var in struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &in) {
		return
	}
	v, err := s.Jobs.Inspect(r.Context(), u.ID, in.URL)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) listJobs(w http.ResponseWriter, r *http.Request) {
	v := s.Jobs.List(auth.UserFrom(r.Context()).ID)
	if v == nil {
		v = []*jobs.View{}
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) createJob(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	var in struct {
		InspectionID string `json:"inspection_id"`
		Items        []int  `json:"items"`
		Format       string `json:"format"`
	}
	if !decode(w, r, &in) {
		return
	}
	if limited(w, s.jobsUser, userKey(u)) {
		return
	}
	v, err := s.Jobs.Create(u.ID, in.InspectionID, in.Items, in.Format)
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *server) getJob(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	v, err := s.Jobs.Get(u.ID, u.IsAdmin(), r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) deleteJob(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if err := s.Jobs.Cancel(u.ID, u.IsAdmin(), r.PathValue("id")); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// events : flux SSE de progression. Un événement « job » à chaque changement
// (au plus 4 par seconde), un commentaire toutes les 15 s pour que Cloudflare
// ne coupe pas la connexion, un événement « gone » si la tâche disparaît.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id := r.PathValue("id")
	v, changed, err := s.Jobs.Watch(u.ID, u.IsAdmin(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(event string, v any) bool {
		data, _ := json.Marshal(v)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send("job", v) || v.Finished() {
		return
	}
	heartbeat := time.NewTicker(s.SSEHeartbeat)
	defer heartbeat.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		case <-changed:
			select { // regroupe les changements rapprochés
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
		// Watch renouvelle aussi le suivi de la tâche (pas d'abandon).
		v, changed, err = s.Jobs.Watch(u.ID, u.IsAdmin(), id)
		if err != nil {
			send("gone", map[string]string{"id": id})
			return
		}
		if !send("job", v) || v.Finished() {
			return
		}
	}
}

// download envoie les morceaux au navigateur au fur et à mesure de leur
// conversion : un WAV direct pour un seul morceau, sinon une archive zip
// construite à la volée (sans compression : le WAV se compresse mal). Rien
// n'est conservé sur le serveur : chaque WAV est supprimé dès son envoi, et
// un envoi interrompu annule la tâche (il faut alors la relancer).
func (s *server) download(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	st, err := s.Jobs.OpenStream(u.ID, u.IsAdmin(), r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	defer st.Close()
	ctx := r.Context()
	rc := http.NewResponseController(w)
	// Pas de délai global : l'envoi dure le temps de la conversion de toute
	// la sélection. Le délai est repoussé à chaque écriture.
	_ = rc.SetWriteDeadline(time.Time{})

	f, err := st.Next(ctx)
	switch {
	case errors.Is(err, io.EOF):
		st.Complete()
		writeErr(w, http.StatusUnprocessableEntity, "Aucun morceau n'a pu être converti")
		return
	case err != nil:
		if ctx.Err() == nil {
			writeErr(w, http.StatusGone, "Téléchargement annulé")
		}
		return
	}

	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Accel-Buffering", "no")
	if st.Single {
		h.Set("Content-Type", "audio/wav")
		h.Set("Content-Disposition", contentDisposition(f.Name))
		h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
		if err := sendFile(rc, w, f.Path, st); err != nil {
			panic(http.ErrAbortHandler) // le navigateur voit un téléchargement échoué
		}
		st.Sent()
		if _, err := st.Next(ctx); !errors.Is(err, io.EOF) {
			panic(http.ErrAbortHandler)
		}
		st.Complete()
		return
	}

	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", contentDisposition(st.Name))
	zw := zip.NewWriter(w)
	now := time.Now()
	for {
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Store, Modified: now})
		if err == nil {
			err = sendFile(rc, dst, f.Path, st)
		}
		if err == nil {
			err = zw.Flush()
		}
		if err == nil {
			err = rc.Flush()
		}
		if err != nil {
			panic(http.ErrAbortHandler) // archive incomplète : le navigateur la marque en échec
		}
		st.Sent()
		f, err = st.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		_ = rc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	}
	if failed := st.Failures(); len(failed) > 0 {
		var b strings.Builder
		b.WriteString("Morceaux non téléchargés :\r\n\r\n")
		for _, t := range failed {
			fmt.Fprintf(&b, "%d. %s - %s : %s\r\n", t.Index, t.Artist, t.Title, t.Error)
		}
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: "ERREURS.txt", Method: zip.Store, Modified: now})
		if err == nil {
			_, err = io.WriteString(dst, b.String())
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	if err := zw.Close(); err != nil {
		panic(http.ErrAbortHandler)
	}
	st.Complete()
}

// sendFile copie un fichier vers le client en repoussant le délai d'écriture
// à chaque bloc (un client bloqué finit par être coupé) et en publiant
// l'avancement.
func sendFile(rc *http.ResponseController, dst io.Writer, path string, st *jobs.Stream) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	buf := make([]byte, 64<<10)
	var sent int64
	for {
		n, rerr := fh.Read(buf)
		if n > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
			if _, err := dst.Write(buf[:n]); err != nil {
				return err
			}
			sent += int64(n)
			st.Progress(sent)
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// contentDisposition : nom ASCII de repli + nom UTF-8 (RFC 6266 / 5987).
func contentDisposition(name string) string {
	var ascii, enc strings.Builder
	for _, r := range name {
		if r >= 0x20 && r < 0x7f && r != '"' && r != '\\' {
			ascii.WriteRune(r)
		} else {
			ascii.WriteByte('_')
		}
	}
	for _, b := range []byte(name) {
		c := rune(b)
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("!#$&+-.^_`|~", c) {
			enc.WriteByte(b)
		} else {
			fmt.Fprintf(&enc, "%%%02X", b)
		}
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii.String(), enc.String())
}
