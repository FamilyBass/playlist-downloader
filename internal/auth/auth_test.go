package auth

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakePlanning imite GET /api/auth/me de Family Planning.
type fakePlanning struct {
	srv     *httptest.Server
	calls   atomic.Int32
	cookies atomic.Value // dernier en-tête Cookie reçu
	status  atomic.Int32
	body    atomic.Value
}

func newFakePlanning(t *testing.T) *fakePlanning {
	t.Helper()
	ref, err := os.ReadFile("testdata/planning_me.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakePlanning{}
	f.status.Store(200)
	f.body.Store(string(ref))
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.cookies.Store(r.Header.Get("Cookie"))
		if r.URL.Path != MePath {
			http.NotFound(w, r)
			return
		}
		c, err := r.Cookie("fp_session")
		if err != nil || c.Value != "bon-jeton" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"non connecté"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(f.status.Load()))
		w.Write([]byte(f.body.Load().(string)))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func request(cookie string) *http.Request {
	r := httptest.NewRequest("GET", "/api/session", nil)
	if cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	return r
}

// Test de contrat : la réponse de référence de Family Planning est bien comprise.
func TestPlanningContract(t *testing.T) {
	f := newFakePlanning(t)
	p := NewPlanning(f.srv.URL+"/", "fp_session", time.Minute)
	u, err := p.Authenticate(request("fp_session=bon-jeton"))
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != 12 || u.Pseudo != "Marie" || u.Role != "volunteer" || u.Status != "active" {
		t.Fatalf("utilisateur mal lu : %+v", u)
	}
}

func TestPlanningOnlyForwardsSessionCookie(t *testing.T) {
	f := newFakePlanning(t)
	p := NewPlanning(f.srv.URL, "fp_session", time.Minute)
	if _, err := p.Authenticate(request("autre=secret; fp_session=bon-jeton; _ga=x")); err != nil {
		t.Fatal(err)
	}
	if got := f.cookies.Load().(string); got != "fp_session=bon-jeton" {
		t.Fatalf("seul le cookie de session doit être transmis, reçu %q", got)
	}
}

func TestPlanningNoCookieNoCall(t *testing.T) {
	f := newFakePlanning(t)
	p := NewPlanning(f.srv.URL, "fp_session", time.Minute)
	if _, err := p.Authenticate(request("")); err != ErrUnauthenticated {
		t.Fatalf("attendu ErrUnauthenticated, reçu %v", err)
	}
	if f.calls.Load() != 0 {
		t.Fatal("aucun appel à Family Planning sans cookie")
	}
}

func TestPlanningExpiredSession(t *testing.T) {
	f := newFakePlanning(t)
	p := NewPlanning(f.srv.URL, "fp_session", time.Minute)
	if _, err := p.Authenticate(request("fp_session=perime")); err != ErrUnauthenticated {
		t.Fatalf("attendu ErrUnauthenticated, reçu %v", err)
	}
}

func TestPlanningUnavailable(t *testing.T) {
	f := newFakePlanning(t)
	p := NewPlanning(f.srv.URL, "fp_session", time.Minute)
	f.status.Store(500)
	if _, err := p.Authenticate(request("fp_session=bon-jeton")); err == nil || !strings.Contains(err.Error(), ErrUnavailable.Error()) {
		t.Fatalf("500 → indisponible, reçu %v", err)
	}
	f.status.Store(200)
	f.body.Store("pas du json")
	if _, err := p.Authenticate(request("fp_session=bon-jeton")); err == nil {
		t.Fatal("réponse illisible → erreur")
	}
	f.srv.Close()
	if _, err := p.Authenticate(request("fp_session=bon-jeton")); err == nil || !strings.Contains(err.Error(), ErrUnavailable.Error()) {
		t.Fatalf("serveur arrêté → indisponible, reçu %v", err)
	}
}

func TestPlanningCache(t *testing.T) {
	f := newFakePlanning(t)
	p := NewPlanning(f.srv.URL, "fp_session", 45*time.Second)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		if _, err := p.Authenticate(request("fp_session=bon-jeton")); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("cache : 1 appel attendu, %d reçus", n)
	}
	for k := range p.cache {
		if strings.Contains(string(k[:]), "bon-jeton") {
			t.Fatal("le cookie ne doit pas servir de clé en clair")
		}
	}

	now = now.Add(46 * time.Second)
	if _, err := p.Authenticate(request("fp_session=bon-jeton")); err != nil {
		t.Fatal(err)
	}
	if n := f.calls.Load(); n != 2 {
		t.Fatalf("après expiration : 2 appels attendus, %d reçus", n)
	}
}

func guarded(a Authenticator) http.Handler {
	g := NewGuard(a, []string{"admin", "volunteer"})
	return g.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(UserFrom(r.Context()).Pseudo))
	}))
}

func TestGuardStatuses(t *testing.T) {
	f := newFakePlanning(t)
	h := guarded(NewPlanning(f.srv.URL, "fp_session", time.Minute))

	cases := []struct {
		cookie, body string
		status       int
		want         int
	}{
		{"fp_session=bon-jeton", `{"id":1,"pseudo":"v","role":"volunteer","status":"active"}`, 200, 200},
		{"fp_session=bon-jeton", `{"id":1,"pseudo":"a","role":"admin","status":"active"}`, 200, 200},
		{"fp_session=bon-jeton", `{"id":1,"pseudo":"v","role":"viewer","status":"active"}`, 200, 403},
		{"fp_session=bon-jeton", `{"id":1,"pseudo":"v","role":"superuser","status":"active"}`, 200, 403},
		{"fp_session=bon-jeton", `{"id":1,"pseudo":"v","role":"volunteer","status":"pending"}`, 200, 403},
		{"fp_session=perime", "", 200, 401},
		{"", "", 200, 401},
		{"fp_session=bon-jeton", "{}", 502, 503},
	}
	for i, c := range cases {
		// Cache neutralisé : un nouveau client par cas.
		h = guarded(NewPlanning(f.srv.URL, "fp_session", time.Nanosecond))
		if c.body != "" {
			f.body.Store(c.body)
		}
		f.status.Store(int32(c.status))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(c.cookie))
		if rec.Code != c.want {
			t.Errorf("cas %d : attendu %d, reçu %d (%s)", i, c.want, rec.Code, rec.Body)
		}
	}
}

func TestParseDevUser(t *testing.T) {
	s, err := ParseDevUser("dev:admin")
	if err != nil || s.U.Pseudo != "dev" || s.U.Role != "admin" || s.U.Status != "active" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := ParseDevUser("dev"); err == nil {
		t.Fatal("format invalide refusé")
	}
}

func TestSameOrigin(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	run := func(allowed, method, origin, ct string) int {
		r := httptest.NewRequest(method, "http://dl.familybass.com/api/jobs", strings.NewReader("{}"))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		SameOrigin(allowed)(ok).ServeHTTP(rec, r)
		return rec.Code
	}
	const site = "https://dl.familybass.com"
	cases := []struct {
		allowed, method, origin, ct string
		want                        int
	}{
		{site, "GET", "", "", 204},
		{site, "POST", site, "application/json", 204},
		{site, "POST", site, "application/json; charset=utf-8", 204},
		{site, "DELETE", site, "application/json", 204},
		{site, "POST", "", "application/json", 403},
		{site, "POST", "https://evil.tld", "application/json", 403},
		{site, "POST", "https://planning.familybass.com", "application/json", 403},
		{site, "POST", site, "text/plain", 403},
		{site, "POST", site, "application/x-www-form-urlencoded", 403},
		{site, "POST", site, "", 403},
		{"", "POST", "http://dl.familybass.com", "application/json", 204}, // même hôte
		{"", "POST", "http://evil.tld", "application/json", 403},
	}
	for i, c := range cases {
		if got := run(c.allowed, c.method, c.origin, c.ct); got != c.want {
			t.Errorf("cas %d (%s %s %q) : attendu %d, reçu %d", i, c.method, c.origin, c.ct, c.want, got)
		}
	}
}
