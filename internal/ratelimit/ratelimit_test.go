package ratelimit

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestCounter(t *testing.T) {
	c := New(2, time.Minute)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	for i, want := range []bool{true, true, false} {
		if ok, _ := c.Hit("u1"); ok != want {
			t.Fatalf("appel %d : %v", i, ok)
		}
	}
	if ok, _ := c.Hit("u2"); !ok {
		t.Fatal("clés indépendantes")
	}
	now = now.Add(61 * time.Second)
	if ok, _ := c.Hit("u1"); !ok {
		t.Fatal("fenêtre réinitialisée")
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("CF-Connecting-IP", "203.0.113.7")
	if got := ClientIP(r); got != "203.0.113.7" {
		t.Fatalf("derrière cloudflared : %s", got)
	}
	r.RemoteAddr = "198.51.100.1:5000"
	if got := ClientIP(r); got != "198.51.100.1" {
		t.Fatalf("client direct ne peut pas usurper l'IP : %s", got)
	}
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("CF-Connecting-IP", "pas une ip")
	if got := ClientIP(r); got != "127.0.0.1" {
		t.Fatalf("en-tête invalide ignoré : %s", got)
	}
}
