package handlers

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"playlist-downloader/internal/auth"
	"playlist-downloader/internal/downloader/downloadertest"
	"playlist-downloader/internal/jobs"
)

// headerAuth : l'en-tête X-Test-User ("id:role") identifie l'utilisateur.
type headerAuth struct{}

func (headerAuth) Authenticate(r *http.Request) (*auth.User, error) {
	v := r.Header.Get("X-Test-User")
	id, role, ok := strings.Cut(v, ":")
	if !ok {
		return nil, auth.ErrUnauthenticated
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	return &auth.User{ID: n, Pseudo: "u" + id, Role: role, Status: "active"}, nil
}

type env struct {
	t    *testing.T
	srv  *httptest.Server
	tool *downloadertest.Tool
}

func newEnv(t *testing.T, rl *RateLimits) *env {
	t.Helper()
	tool := &downloadertest.Tool{Inspection: downloadertest.Playlist(3, 180)}
	m := jobs.New(jobs.Config{
		WorkDir: t.TempDir(), MaxTracks: 50, MaxTrackDuration: 20 * time.Minute,
		MaxJobBytes: 2 << 30, MaxQueued: 2, TTL: 30 * time.Minute, AbandonAfter: 10 * time.Minute,
	}, tool, nil)
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx)
	h := New(Options{
		Jobs:          m,
		Guard:         auth.NewGuard(headerAuth{}, []string{"admin", "volunteer"}),
		AllowedOrigin: "https://dl.familybass.com",
		LoginURL:      "https://planning.familybass.com/",
		Version:       "v-test",
		WorkDir:       t.TempDir(),
		MaxTracks:     50, MaxTrackMin: 20,
		Tools:        func() Tools { return Tools{YtDlp: "2026.01.01", Ffmpeg: "ffmpeg version 7"} },
		Static:       fstest.MapFS{"index.html": {Data: []byte("<html>SPA</html>")}, "assets/app.js": {Data: []byte("x")}},
		RateLimits:   rl,
		SSEHeartbeat: 50 * time.Millisecond,
	})
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); m.Close(); cancel() })
	return &env{t: t, srv: srv, tool: tool}
}

func (e *env) do(user, method, path string, body any) *http.Response {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if method != "GET" {
		req.Header.Set("Origin", "https://dl.familybass.com")
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp
}

func (e *env) expect(want int, user, method, path string, body any, out any) {
	e.t.Helper()
	resp := e.do(user, method, path, body)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		e.t.Fatalf("%s %s : attendu %d, reçu %d (%s)", method, path, want, resp.StatusCode, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			e.t.Fatalf("%s : %v", b, err)
		}
	}
}

const alice, bob, admin = "1:volunteer", "2:volunteer", "3:admin"

// startJob analyse, lance un téléchargement et attend que le premier morceau
// soit prêt (moment où l'IHM déclenche le téléchargement).
func (e *env) startJob(user string, items ...int) jobs.View {
	e.t.Helper()
	var ins jobs.InspectionView
	e.expect(200, user, "POST", "/api/inspect", map[string]string{"url": "https://www.youtube.com/playlist?list=PL1"}, &ins)
	var v jobs.View
	e.expect(201, user, "POST", "/api/jobs", map[string]any{"inspection_id": ins.ID, "items": items, "format": "wav16"}, &v)
	deadline := time.Now().Add(5 * time.Second)
	for !v.Ready && !v.Finished() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		e.expect(200, user, "GET", "/api/jobs/"+v.ID, nil, &v)
	}
	if !v.Ready {
		e.t.Fatalf("tâche : %+v", v)
	}
	return v
}

func (e *env) waitFinished(user, id string) jobs.View {
	e.t.Helper()
	var v jobs.View
	deadline := time.Now().Add(5 * time.Second)
	for !v.Finished() && time.Now().Before(deadline) {
		e.expect(200, user, "GET", "/api/jobs/"+id, nil, &v)
		time.Sleep(20 * time.Millisecond)
	}
	return v
}

func TestPublicRoutes(t *testing.T) {
	e := newEnv(t, nil)
	var h map[string]any
	e.expect(200, "", "GET", "/api/health", nil, &h)
	if h["status"] != "ok" || h["tools_ok"] != true || h["version"] != nil {
		t.Fatalf("health public sans détails : %v", h)
	}
	e.expect(200, admin, "GET", "/api/health", nil, &h)
	if h["version"] != "v-test" || h["tools"] == nil {
		t.Fatalf("health admin avec détails : %v", h)
	}
	var c map[string]any
	e.expect(200, "", "GET", "/api/config", nil, &c)
	if c["login_url"] != "https://planning.familybass.com/" || c["max_tracks"] != float64(50) {
		t.Fatalf("config : %v", c)
	}
}

func TestAuthRequired(t *testing.T) {
	e := newEnv(t, nil)
	for _, p := range []string{"/api/session", "/api/jobs", "/api/jobs/abc", "/api/jobs/abc/events", "/api/jobs/abc/download"} {
		e.expect(401, "", "GET", p, nil, nil)
	}
	e.expect(401, "", "POST", "/api/inspect", map[string]string{"url": "x"}, nil)
	e.expect(403, "4:viewer", "GET", "/api/session", nil, nil)
	var s map[string]any
	e.expect(200, alice, "GET", "/api/session", nil, &s)
	if s["pseudo"] != "u1" || s["role"] != "volunteer" {
		t.Fatalf("session : %v", s)
	}
}

func TestCSRF(t *testing.T) {
	e := newEnv(t, nil)
	body := strings.NewReader(`{"url":"https://www.youtube.com/playlist?list=PL1"}`)
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/inspect", body)
	req.Header.Set("X-Test-User", alice)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.tld")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("origine étrangère : %d", resp.StatusCode)
	}
	if e.tool.Inspected() != 0 {
		t.Fatal("aucune analyse ne doit partir")
	}
}

func TestDownloadZip(t *testing.T) {
	e := newEnv(t, nil)
	e.tool.FailFetch = map[string]error{e.tool.Inspection.Entries[2].URL: errors.New("boom")}
	v := e.startJob(alice, 1, 2, 3)

	// Les autres utilisateurs ne voient rien, un admin si.
	e.expect(404, bob, "GET", "/api/jobs/"+v.ID, nil, nil)
	e.expect(404, bob, "GET", "/api/jobs/"+v.ID+"/download", nil, nil)
	e.expect(404, bob, "DELETE", "/api/jobs/"+v.ID, nil, nil)
	e.expect(200, admin, "GET", "/api/jobs/"+v.ID, nil, nil)

	resp := e.do(alice, "GET", "/api/jobs/"+v.ID+"/download", nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("zip : %d %s", resp.StatusCode, b)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="Ma playlist.zip"`) {
		t.Fatalf("Content-Disposition : %s", cd)
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if len(zr.File) != 3 || names[0] != "01 - Artiste - Titre 1.wav" || names[1] != "02 - Artiste - Titre 2.wav" ||
		names[2] != "ERREURS.txt" || zr.File[0].Method != zip.Store || zr.File[0].UncompressedSize64 != 1000 {
		t.Fatalf("contenu du zip : %v", names)
	}
	rc, _ := zr.File[2].Open()
	txt, _ := io.ReadAll(rc)
	if !strings.Contains(string(txt), "3. Artiste - Titre 3 : erreur inattendue") {
		t.Fatalf("ERREURS.txt : %s", txt)
	}

	v = e.waitFinished(alice, v.ID)
	if v.State != jobs.JobDone || v.Done != 2 || v.Failed != 1 {
		t.Fatalf("tâche : %+v", v)
	}
	// Rien n'est conservé : pas de second téléchargement.
	e.expect(410, alice, "GET", "/api/jobs/"+v.ID+"/download", nil, nil)

	var list []jobs.View
	e.expect(200, alice, "GET", "/api/jobs", nil, &list)
	if len(list) != 1 {
		t.Fatalf("liste : %d", len(list))
	}
	e.expect(200, bob, "GET", "/api/jobs", nil, &list)
	if len(list) != 0 {
		t.Fatal("liste vide pour Bob")
	}
	e.expect(204, alice, "DELETE", "/api/jobs/"+v.ID, nil, nil)
	e.expect(404, alice, "GET", "/api/jobs/"+v.ID, nil, nil)
}

func TestDownloadSingleWAV(t *testing.T) {
	e := newEnv(t, nil)
	v := e.startJob(alice, 2)
	resp := e.do(alice, "GET", "/api/jobs/"+v.ID+"/download", nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(b) != 1000 || resp.Header.Get("Content-Type") != "audio/wav" || resp.ContentLength != 1000 {
		t.Fatalf("WAV : %d %d %s", resp.StatusCode, len(b), resp.Header.Get("Content-Type"))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="Artiste - Titre 2.wav"`) || !strings.Contains(cd, "filename*=UTF-8''Artiste%20-%20Titre%202.wav") {
		t.Fatalf("Content-Disposition : %s", cd)
	}
	if v := e.waitFinished(alice, v.ID); v.State != jobs.JobDone {
		t.Fatalf("tâche : %+v", v)
	}
}

func TestDownloadAllFailed(t *testing.T) {
	e := newEnv(t, nil)
	e.tool.Block = make(chan struct{})
	e.tool.FailFetch = map[string]error{e.tool.Inspection.Entries[0].URL: errors.New("boom")}
	var ins jobs.InspectionView
	e.expect(200, alice, "POST", "/api/inspect", map[string]string{"url": "https://www.youtube.com/playlist?list=PL1"}, &ins)
	var v jobs.View
	e.expect(201, alice, "POST", "/api/jobs", map[string]any{"inspection_id": ins.ID, "items": []int{1}}, &v)
	go func() { time.Sleep(100 * time.Millisecond); close(e.tool.Block) }()
	e.expect(422, alice, "GET", "/api/jobs/"+v.ID+"/download", nil, nil)
	if v := e.waitFinished(alice, v.ID); v.State != jobs.JobFailed {
		t.Fatalf("tâche : %+v", v)
	}
}

// Connexion coupée en plein envoi : la tâche est annulée et tout est supprimé.
func TestDownloadInterrupted(t *testing.T) {
	e := newEnv(t, nil)
	e.tool.Size = 4 << 20
	v := e.startJob(alice, 1, 2, 3)
	resp := e.do(alice, "GET", "/api/jobs/"+v.ID+"/download", nil)
	io.ReadFull(resp.Body, make([]byte, 1000))
	resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := e.do(alice, "GET", "/api/jobs/"+v.ID, nil)
		r.Body.Close()
		if r.StatusCode == 404 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("tâche annulée après l'interruption")
}

func TestInspectErrors(t *testing.T) {
	e := newEnv(t, nil)
	e.expect(400, alice, "POST", "/api/inspect", map[string]string{"url": "https://evil.tld/x"}, nil)
	resp := e.do(alice, "POST", "/api/inspect", nil)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("corps vide : %d", resp.StatusCode)
	}
	e.expect(404, alice, "POST", "/api/jobs", map[string]any{"inspection_id": "inconnue", "items": []int{1}}, nil)
}

func TestSSE(t *testing.T) {
	e := newEnv(t, nil)
	e.tool.Block = make(chan struct{})
	var ins jobs.InspectionView
	e.expect(200, alice, "POST", "/api/inspect", map[string]string{"url": "https://www.youtube.com/playlist?list=PL1"}, &ins)
	var v jobs.View
	e.expect(201, alice, "POST", "/api/jobs", map[string]any{"inspection_id": ins.ID, "items": []int{1}}, &v)

	resp := e.do(alice, "GET", "/api/jobs/"+v.ID+"/events", nil)
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("type : %s", resp.Header.Get("Content-Type"))
	}
	go func() {
		time.Sleep(600 * time.Millisecond) // laisse passer quelques heartbeats
		close(e.tool.Block)
		d := e.do(alice, "GET", "/api/jobs/"+v.ID+"/download", nil) // le navigateur récupère le fichier
		io.Copy(io.Discard, d.Body)
		d.Body.Close()
	}()

	sc := bufio.NewScanner(resp.Body)
	var last jobs.View
	pings, events := 0, 0
	for sc.Scan() {
		line := sc.Text()
		if line == ": ping" {
			pings++
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			events++
			json.Unmarshal([]byte(data), &last)
		}
	}
	if events < 2 || last.State != jobs.JobDone {
		t.Fatalf("événements : %d, dernier état %s", events, last.State)
	}
	if pings == 0 {
		t.Fatal("au moins un heartbeat attendu")
	}
}

func TestRateLimits(t *testing.T) {
	e := newEnv(t, &RateLimits{InspectPerUser: 2, InspectPerIP: 100, InspectWindow: time.Minute, JobsPerUser: 1, JobsWindow: time.Minute})
	body := map[string]string{"url": "https://www.youtube.com/playlist?list=PL1"}
	e.expect(200, alice, "POST", "/api/inspect", body, nil)
	e.expect(200, alice, "POST", "/api/inspect", body, nil)
	resp := e.do(alice, "POST", "/api/inspect", body)
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("limite par utilisateur : %d", resp.StatusCode)
	}
	e.expect(200, bob, "POST", "/api/inspect", body, nil)
}

func TestSPAAndHeaders(t *testing.T) {
	e := newEnv(t, nil)
	resp := e.do("", "GET", "/une/route/du/front", nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "<html>SPA</html>" {
		t.Fatalf("fallback SPA : %d %s", resp.StatusCode, b)
	}
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if resp.Header.Get(h) == "" {
			t.Errorf("en-tête %s manquant", h)
		}
	}
	e.expect(404, "", "GET", "/api/inconnue", nil, nil)
	resp = e.do("", "GET", "/assets/app.js", nil)
	resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Fatal("assets mis en cache")
	}
}

func TestContentDisposition(t *testing.T) {
	got := contentDisposition(`01 - Beyoncé "live".wav`)
	want := `attachment; filename="01 - Beyonc_ _live_.wav"; filename*=UTF-8''01%20-%20Beyonc%C3%A9%20%22live%22.wav`
	if got != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
}
