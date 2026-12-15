// Package ratelimit limite le débit par clé (utilisateur, IP) sur une fenêtre
// fixe. Repris de Family Planning (copié, pas mutualisé).
package ratelimit

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxTrackedEntries = 10000 // garde-fou mémoire

type window struct {
	n     int
	reset time.Time
}

// Counter compte des événements par clé dans une fenêtre de temps fixe.
type Counter struct {
	mu  sync.Mutex
	m   map[string]*window
	max int
	per time.Duration
	now func() time.Time
}

func New(max int, per time.Duration) *Counter {
	return &Counter{m: map[string]*window{}, max: max, per: per, now: time.Now}
}

// Hit enregistre un événement ; ok vaut false une fois la limite dépassée.
func (c *Counter) Hit(key string) (ok bool, retry time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	w := c.m[key]
	if w == nil || !now.Before(w.reset) {
		if len(c.m) >= maxTrackedEntries {
			for k, w := range c.m {
				if !now.Before(w.reset) {
					delete(c.m, k)
				}
			}
		}
		w = &window{reset: now.Add(c.per)}
		c.m[key] = w
	}
	w.n++
	return w.n <= c.max, w.reset.Sub(now)
}

// ClientIP renvoie l'IP du visiteur. L'application n'écoute qu'en local
// derrière cloudflared : si la connexion vient du loopback, l'en-tête
// CF-Connecting-IP (posé par Cloudflare) est fiable. Sinon on utilise
// l'adresse de la connexion.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if cf := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); cf != nil {
			return cf.String()
		}
	}
	return host
}
