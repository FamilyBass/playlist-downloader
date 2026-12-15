// Package config charge la configuration depuis les variables d'environnement
// (préfixe FAMILY_DL_). Aucun chemin ni URL en dur : le même binaire tourne sur
// le Pi, dans un LXC ou dans un conteneur sans recompilation.
package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr    string // adresse d'écoute (127.0.0.1:8081 par défaut)
	WorkDir string // WAV temporaires (purgé au démarrage)
	DataDir string // journal d'audit, cache yt-dlp

	YtDlpPath       string
	FfmpegPath      string
	YtDlpCookies    string // fichier cookies.txt optionnel (vérification anti-robot YouTube)
	YtDlpJSRuntimes string // valeur optionnelle de --js-runtimes (ex. "deno", "node:/usr/bin/node")

	PlanningURL      string   // URL interne de Family Planning (appel de /api/auth/me)
	PlanningLoginURL string   // page de connexion publique de Family Planning
	SessionCookie    string   // nom du cookie de session de Family Planning
	AllowedRoles     []string // rôles autorisés
	AllowedOrigin    string   // Origin attendu sur les requêtes qui modifient (vide = même hôte)
	AuthCacheTTL     time.Duration
	DevUser          string // "pseudo:role" : authentification factice (boucle locale uniquement)

	MaxTracks        int
	MaxTrackDuration time.Duration
	MaxJobBytes      int64
	MinFreeBytes     int64
	MaxQueued        int
	JobTTL           time.Duration
	AbandonAfter     time.Duration
	AuditRetention   time.Duration
}

func getenv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// Load lit l'environnement et valide les valeurs.
func Load() (Config, error) {
	var errs []string
	num := func(key string, def int) int {
		v := getenv(key, "")
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Sprintf("%s : entier positif attendu (reçu %q)", key, v))
			return def
		}
		return n
	}

	c := Config{
		Addr:             getenv("FAMILY_DL_ADDR", "127.0.0.1:8081"),
		WorkDir:          getenv("FAMILY_DL_WORK_DIR", "work"),
		DataDir:          getenv("FAMILY_DL_DATA_DIR", "data"),
		YtDlpPath:        getenv("FAMILY_DL_YTDLP_PATH", "yt-dlp"),
		FfmpegPath:       getenv("FAMILY_DL_FFMPEG_PATH", "ffmpeg"),
		YtDlpCookies:     getenv("FAMILY_DL_YTDLP_COOKIES", ""),
		YtDlpJSRuntimes:  getenv("FAMILY_DL_YTDLP_JS_RUNTIMES", ""),
		PlanningURL:      strings.TrimRight(getenv("FAMILY_DL_PLANNING_URL", "http://127.0.0.1:8080"), "/"),
		PlanningLoginURL: getenv("FAMILY_DL_PLANNING_LOGIN_URL", ""),
		SessionCookie:    getenv("FAMILY_DL_SESSION_COOKIE", "fp_session"),
		AllowedRoles:     splitList(getenv("FAMILY_DL_ALLOWED_ROLES", "admin,volunteer")),
		AllowedOrigin:    strings.TrimRight(getenv("FAMILY_DL_ALLOWED_ORIGIN", ""), "/"),
		AuthCacheTTL:     time.Duration(num("FAMILY_DL_AUTH_CACHE_SECONDS", 45)) * time.Second,
		DevUser:          getenv("FAMILY_DL_DEV_USER", ""),
		MaxTracks:        num("FAMILY_DL_MAX_TRACKS", 50),
		MaxTrackDuration: time.Duration(num("FAMILY_DL_MAX_TRACK_MINUTES", 20)) * time.Minute,
		MaxJobBytes:      int64(num("FAMILY_DL_MAX_JOB_MB", 2048)) << 20,
		MinFreeBytes:     int64(num("FAMILY_DL_MIN_FREE_MB", 1024)) << 20,
		MaxQueued:        num("FAMILY_DL_MAX_QUEUED", 2),
		JobTTL:           time.Duration(num("FAMILY_DL_JOB_TTL_MINUTES", 30)) * time.Minute,
		// Tâche abandonnée (page fermée, plus aucune connexion) : annulée après ce délai.
		// Assez long pour qu'un téléphone mis en veille quelques minutes ne perde rien.
		AbandonAfter:   time.Duration(num("FAMILY_DL_ABANDON_MINUTES", 10)) * time.Minute,
		AuditRetention: time.Duration(num("FAMILY_DL_AUDIT_DAYS", 30)) * 24 * time.Hour,
	}

	if len(c.AllowedRoles) == 0 {
		errs = append(errs, "FAMILY_DL_ALLOWED_ROLES : au moins un rôle attendu")
	}
	if c.DevUser != "" && !IsLoopbackAddr(c.Addr) {
		errs = append(errs, fmt.Sprintf("FAMILY_DL_DEV_USER est refusé : l'adresse d'écoute %q n'est pas une adresse de boucle locale", c.Addr))
	}
	if c.AllowedOrigin != "" && !strings.HasPrefix(c.AllowedOrigin, "http://") && !strings.HasPrefix(c.AllowedOrigin, "https://") {
		errs = append(errs, "FAMILY_DL_ALLOWED_ORIGIN : origine complète attendue (ex. https://dl.familybass.com)")
	}
	if len(errs) > 0 {
		return c, fmt.Errorf("configuration invalide :\n  - %s", strings.Join(errs, "\n  - "))
	}
	return c, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// IsLoopbackAddr indique si une adresse d'écoute (host:port) n'accepte que des
// connexions locales. ":8081" (toutes interfaces) ne l'est pas.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
