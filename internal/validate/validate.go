// Package validate contrôle les URL avant tout appel à un processus externe
// et assainit les noms de fichiers proposés au téléchargement.
package validate

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Platform string

const (
	YouTube    Platform = "youtube"
	SoundCloud Platform = "soundcloud"
)

// Hôtes acceptés pour l'URL saisie par l'utilisateur.
var sourceHosts = map[string]Platform{
	"youtube.com":        YouTube,
	"www.youtube.com":    YouTube,
	"m.youtube.com":      YouTube,
	"music.youtube.com":  YouTube,
	"youtu.be":           YouTube,
	"soundcloud.com":     SoundCloud,
	"www.soundcloud.com": SoundCloud,
	"m.soundcloud.com":   SoundCloud,
	"on.soundcloud.com":  SoundCloud,
}

// Hôtes supplémentaires acceptés pour les URL de morceaux renvoyées par
// yt-dlp lors de l'analyse d'une playlist (jamais pour une saisie utilisateur).
var entryOnlyHosts = map[string]Platform{
	"api.soundcloud.com":    SoundCloud,
	"api-v2.soundcloud.com": SoundCloud,
}

const maxURLLen = 2048

var (
	ErrEmpty       = errors.New("adresse vide")
	ErrTooLong     = errors.New("adresse trop longue")
	ErrInvalid     = errors.New("adresse invalide")
	ErrScheme      = errors.New("seules les adresses https:// sont acceptées")
	ErrUnsupported = errors.New("seules les adresses YouTube et SoundCloud sont acceptées")
)

// SourceURL valide une URL saisie par l'utilisateur et la renvoie normalisée.
func SourceURL(raw string) (string, Platform, error) {
	return check(raw, sourceHosts, nil)
}

// EntryURL valide l'URL d'un morceau issue de l'analyse d'une playlist.
func EntryURL(raw string) (string, Platform, error) {
	return check(raw, sourceHosts, entryOnlyHosts)
}

func check(raw string, hosts, extra map[string]Platform) (string, Platform, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", ErrEmpty
	}
	if len(raw) > maxURLLen {
		return "", "", ErrTooLong
	}
	if !utf8.ValidString(raw) {
		return "", "", ErrInvalid
	}
	for _, r := range raw {
		// Espaces, retours ligne, caractères de contrôle ou invisibles : refusés.
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' || unicode.Is(unicode.Cf, r) {
			return "", "", ErrInvalid
		}
	}
	if !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return "", "", ErrScheme
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return "", "", ErrInvalid
	}
	if u.Scheme != "https" {
		return "", "", ErrScheme
	}
	if u.User != nil {
		return "", "", ErrInvalid
	}
	if p := u.Port(); p != "" && p != "443" {
		return "", "", ErrUnsupported
	}
	host := strings.ToLower(u.Hostname())
	platform, ok := hosts[host]
	if !ok && extra != nil {
		platform, ok = extra[host]
	}
	if !ok {
		return "", "", ErrUnsupported
	}
	u.Host = host
	u.Fragment = ""
	u.RawFragment = ""
	return u.String(), platform, nil
}

// ThumbnailURL renvoie l'URL d'une miniature si elle provient d'un hôte
// d'images connu (autorisé par la CSP), sinon "".
func ThumbnailURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "i.ytimg.com" || strings.HasSuffix(host, ".ytimg.com") ||
		strings.HasSuffix(host, ".sndcdn.com") || host == "lh3.googleusercontent.com" {
		return u.String()
	}
	return ""
}

var reservedWindows = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// FileName assainit un nom de fichier (sans extension) : caractères interdits
// sous Windows/Linux/macOS, séparateurs de chemin, caractères de contrôle,
// points et espaces en bord, noms réservés, longueur maximale en octets.
func FileName(s string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = 150
	}
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Cf, r),
			strings.ContainsRune(`<>:"/\|?*`, r), unicode.IsSpace(r):
			r = ' '
		}
		if r == ' ' {
			if space {
				continue
			}
			space = true
		} else {
			space = false
		}
		b.WriteRune(r)
	}
	out := strings.Trim(b.String(), " .")
	if len(out) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = strings.Trim(out[:cut], " .")
	}
	if base, _, _ := strings.Cut(out, "."); reservedWindows[strings.ToUpper(strings.TrimSpace(base))] {
		out = "_" + out
	}
	if out == "" {
		return "piste"
	}
	return out
}
