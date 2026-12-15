// Package auth délègue l'authentification à Family Planning : le cookie de
// session (partagé sur le domaine parent) est transmis à GET /api/auth/me,
// et la réponse décide de l'accès. Aucun mot de passe ni session ici.
package auth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// User : sous-ensemble de la réponse de Family Planning (contrat : id, pseudo,
// role, status ; les champs inconnus sont ignorés).
type User struct {
	ID     int64  `json:"id"`
	Pseudo string `json:"pseudo"`
	Role   string `json:"role"`
	Status string `json:"status"`
}

func (u *User) IsAdmin() bool { return u != nil && u.Role == "admin" }

var (
	ErrUnauthenticated = errors.New("connexion requise")
	ErrUnavailable     = errors.New("service d'authentification indisponible")
)

// Authenticator identifie l'utilisateur d'une requête. Implémentations :
// Planning (production), Static (tests et développement local).
type Authenticator interface {
	Authenticate(r *http.Request) (*User, error)
}

// MePath : endpoint de Family Planning (contrat versionné, ajouts seulement).
const MePath = "/api/auth/me"

const (
	maxCacheEntries = 1000
	requestTimeout  = 3 * time.Second
)

type cacheEntry struct {
	user User
	exp  time.Time
}

// Planning interroge Family Planning et met le résultat en cache quelques
// dizaines de secondes (clé = SHA-256 du cookie, jamais le cookie en clair).
type Planning struct {
	BaseURL    string
	CookieName string
	TTL        time.Duration
	Client     *http.Client
	now        func() time.Time

	mu    sync.Mutex
	cache map[[32]byte]cacheEntry
}

func NewPlanning(baseURL, cookieName string, ttl time.Duration) *Planning {
	return &Planning{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		CookieName: cookieName,
		TTL:        ttl,
		Client: &http.Client{
			Timeout: requestTimeout,
			// Family Planning ne doit pas rediriger : on ne suit rien.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now:   time.Now,
		cache: map[[32]byte]cacheEntry{},
	}
}

func (p *Planning) Authenticate(r *http.Request) (*User, error) {
	cookies := r.CookiesNamed(p.CookieName)
	if len(cookies) == 0 {
		return nil, ErrUnauthenticated
	}
	// Seul le cookie de session est transmis (pas les autres cookies du domaine).
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	header := strings.Join(parts, "; ")
	key := sha256.Sum256([]byte(header))

	now := p.now()
	p.mu.Lock()
	if e, ok := p.cache[key]; ok && now.Before(e.exp) {
		p.mu.Unlock()
		u := e.user
		return &u, nil
	}
	p.mu.Unlock()

	u, err := p.fetch(r.Context(), header)
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	if len(p.cache) >= maxCacheEntries {
		for k, e := range p.cache {
			if !now.Before(e.exp) {
				delete(p.cache, k)
			}
		}
		if len(p.cache) >= maxCacheEntries {
			clear(p.cache)
		}
	}
	p.cache[key] = cacheEntry{user: *u, exp: now.Add(p.TTL)}
	p.mu.Unlock()
	return u, nil
}

func (p *Planning) fetch(ctx context.Context, cookieHeader string) (*User, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+MePath, nil)
	if err != nil {
		return nil, fmt.Errorf("%w : %v", ErrUnavailable, err)
	}
	req.Header.Set("Cookie", cookieHeader)
	req.Header.Set("Accept", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w : %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, ErrUnauthenticated
	default:
		return nil, fmt.Errorf("%w : statut %d", ErrUnavailable, resp.StatusCode)
	}
	var u User
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&u); err != nil {
		return nil, fmt.Errorf("%w : réponse illisible", ErrUnavailable)
	}
	if u.ID <= 0 {
		return nil, ErrUnauthenticated
	}
	return &u, nil
}

// Static renvoie toujours le même utilisateur (tests, développement local).
type Static struct{ U User }

func (s *Static) Authenticate(*http.Request) (*User, error) {
	u := s.U
	return &u, nil
}

// ParseDevUser lit FAMILY_DL_DEV_USER ("pseudo:role").
func ParseDevUser(v string) (*Static, error) {
	pseudo, role, ok := strings.Cut(v, ":")
	if !ok || strings.TrimSpace(pseudo) == "" || strings.TrimSpace(role) == "" {
		return nil, fmt.Errorf("FAMILY_DL_DEV_USER : format attendu pseudo:role")
	}
	return &Static{U: User{ID: 1, Pseudo: strings.TrimSpace(pseudo), Role: strings.TrimSpace(role), Status: "active"}}, nil
}

type ctxKey struct{}

func UserFrom(ctx context.Context) *User {
	u, _ := ctx.Value(ctxKey{}).(*User)
	return u
}

func WithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, ctxKey{}, u)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// Guard applique l'authentification et la liste des rôles autorisés.
type Guard struct {
	Auth  Authenticator
	roles map[string]bool
}

func NewGuard(a Authenticator, roles []string) *Guard {
	m := map[string]bool{}
	for _, r := range roles {
		m[r] = true
	}
	return &Guard{Auth: a, roles: m}
}

// Check renvoie l'utilisateur autorisé, ou le code HTTP et le message d'erreur.
func (g *Guard) Check(r *http.Request) (*User, int, string) {
	u, err := g.Auth.Authenticate(r)
	switch {
	case errors.Is(err, ErrUnavailable):
		return nil, http.StatusServiceUnavailable, "service d'authentification (Family Planning) indisponible, réessayez dans un instant"
	case err != nil || u == nil:
		return nil, http.StatusUnauthorized, "connexion requise"
	case u.Status != "active":
		return nil, http.StatusForbidden, "compte en attente de validation"
	case !g.roles[u.Role]:
		return nil, http.StatusForbidden, "accès réservé aux bénévoles et organisateurs"
	}
	return u, 0, ""
}

// Require : 401 non connecté, 403 rôle/statut refusé, 503 Family Planning injoignable.
func (g *Guard) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, code, msg := g.Check(r)
		if u == nil {
			writeErr(w, code, msg)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), u)))
	})
}

// Optional renvoie l'utilisateur autorisé s'il y en a un, sinon nil (sans
// interroger Family Planning en l'absence de cookie).
func (g *Guard) Optional(r *http.Request) *User {
	u, _, _ := g.Check(r)
	return u
}

// SameOrigin protège contre le CSRF (le cookie est partagé entre
// sous-domaines) : toute méthode qui modifie exige un en-tête Origin égal à
// allowed (ou, si allowed est vide, à l'hôte de la requête) et un corps JSON.
func SameOrigin(allowed string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			origin := r.Header.Get("Origin")
			if origin == "" || !originOK(origin, allowed, r.Host) {
				writeErr(w, http.StatusForbidden, "origine de la requête refusée")
				return
			}
			ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
			if ct != "application/json" {
				writeErr(w, http.StatusForbidden, "Content-Type application/json requis")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func originOK(origin, allowed, host string) bool {
	origin = strings.TrimRight(origin, "/")
	if allowed != "" {
		return strings.EqualFold(origin, allowed)
	}
	_, rest, ok := strings.Cut(origin, "://")
	return ok && host != "" && strings.EqualFold(rest, host)
}
