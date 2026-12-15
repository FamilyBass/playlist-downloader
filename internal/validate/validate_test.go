package validate

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSourceURLAccepted(t *testing.T) {
	cases := map[string]Platform{
		"https://www.youtube.com/playlist?list=PL123":       YouTube,
		"https://youtube.com/watch?v=dQw4w9WgXcQ&list=PL1":  YouTube,
		"https://m.youtube.com/watch?v=dQw4w9WgXcQ":         YouTube,
		"https://music.youtube.com/playlist?list=OLAK5uy_x": YouTube,
		"https://youtu.be/dQw4w9WgXcQ":                      YouTube,
		"  https://WWW.YouTube.com/playlist?list=PL123  ":   YouTube,
		"https://www.youtube.com:443/watch?v=dQw4w9WgXcQ":   YouTube,
		"https://soundcloud.com/artiste/sets/mon-set":       SoundCloud,
		"https://on.soundcloud.com/AbCdE":                   SoundCloud,
		"https://m.soundcloud.com/artiste/titre":            SoundCloud,
		"https://soundcloud.com/artiste/titre#t=1:00":       SoundCloud,
	}
	for in, want := range cases {
		got, p, err := SourceURL(in)
		if err != nil || p != want {
			t.Errorf("%q : attendu %s, reçu %s (%v)", in, want, p, err)
			continue
		}
		if strings.Contains(got, "#") || strings.Contains(got, ":443") || got != strings.TrimSpace(got) {
			t.Errorf("%q : non normalisée : %q", in, got)
		}
	}
}

func TestSourceURLRejected(t *testing.T) {
	cases := []string{
		"",
		"   ",
		"http://www.youtube.com/watch?v=x", // pas https
		"file:///etc/passwd",               // schéma local
		"https://localhost/",               // hôte interne
		"https://127.0.0.1/",               // IP
		"https://169.254.169.254/latest/meta-data",  // métadonnées cloud
		"https://youtube.com.evil.tld/watch?v=x",    // sous-domaine piégé
		"https://evil.tld/youtube.com",              // hôte autre
		"https://notyoutube.com/watch?v=x",          // suffixe piégé
		"https://evil.tld#@youtube.com",             // fragment piégé
		"https://youtube.com@evil.tld/",             // identifiants
		"https://user:pw@www.youtube.com/watch?v=x", // identifiants
		"https://www.youtube.com:8443/watch?v=x",    // port
		"https://www.youtube.com/watch?v=x\nfoo",    // retour ligne
		"https://www.youtube.com/watch?v=x y",       // espace interne
		"https://www.youtube.com/watch?v=x\x00",     // octet nul
		"https://www.youtube.com/watch?v=​x",        // caractère invisible
		"https:\\\\www.youtube.com\\watch",          // antislash
		"https:www.youtube.com/watch?v=x",           // opaque
		"--exec=rm -rf /",                           // option déguisée
		"-o/tmp/x https://youtube.com/watch?v=x",    // option déguisée
		"ytsearch:never gonna give you up",          // recherche yt-dlp
		"https://api.soundcloud.com/tracks/1",       // réservé aux entrées de playlist
		"https://" + strings.Repeat("a", 3000) + ".youtube.com/",
	}
	for _, in := range cases {
		if got, _, err := SourceURL(in); err == nil {
			t.Errorf("%q devrait être refusée (reçu %q)", in, got)
		}
	}
}

func TestEntryURL(t *testing.T) {
	if _, _, err := EntryURL("https://api.soundcloud.com/tracks/123"); err != nil {
		t.Errorf("api.soundcloud.com doit être accepté pour une entrée : %v", err)
	}
	if _, _, err := EntryURL("https://www.youtube.com/watch?v=dQw4w9WgXcQ"); err != nil {
		t.Error(err)
	}
	if _, _, err := EntryURL("https://evil.tld/"); err == nil {
		t.Error("hôte inconnu refusé")
	}
}

func TestThumbnailURL(t *testing.T) {
	ok := []string{
		"https://i.ytimg.com/vi/x/hqdefault.jpg?sqp=abc",
		"https://i9.ytimg.com/vi/x/mq.jpg",
		"https://i1.sndcdn.com/artworks-000-t500x500.jpg",
		"https://lh3.googleusercontent.com/abc=w120",
	}
	for _, in := range ok {
		if ThumbnailURL(in) == "" {
			t.Errorf("%q devrait être acceptée", in)
		}
	}
	ko := []string{"http://i.ytimg.com/x.jpg", "https://evil.tld/x.jpg", "javascript:alert(1)", "https://ytimg.com.evil.tld/x", ""}
	for _, in := range ko {
		if ThumbnailURL(in) != "" {
			t.Errorf("%q devrait être refusée", in)
		}
	}
}

func TestFileName(t *testing.T) {
	cases := map[string]string{
		"01 - Artiste - Titre":  "01 - Artiste - Titre",
		"AC/DC - Back In Black": "AC DC - Back In Black",
		`a<b>c:d"e/f\g|h?i*j`:   "a b c d e f g h i j",
		"../../etc/passwd":      "etc passwd",
		"..":                    "piste",
		"":                      "piste",
		"   . titre .  ":        "titre",
		"ligne1\nligne2\tfin":   "ligne1 ligne2 fin",
		"con":                   "_con",
		"NUL.wav":               "_NUL.wav",
		"Beyoncé — Déjà vu ✨":   "Beyoncé — Déjà vu ✨",
		"a‮b":                   "a b",
	}
	for in, want := range cases {
		if got := FileName(in, 150); got != want {
			t.Errorf("FileName(%q) = %q, attendu %q", in, got, want)
		}
	}
	long := FileName(strings.Repeat("é", 200), 101)
	if len(long) > 101 || !utf8.ValidString(long) {
		t.Errorf("troncature incorrecte : %d octets, valide=%v", len(long), utf8.ValidString(long))
	}
}
