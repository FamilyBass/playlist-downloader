package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadDotEnv(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("# commentaire\r\nFD_TEST_A=un\r\nexport FD_TEST_B=\"deux mots\"\nFD_TEST_C=\nFD_TEST_D=env-fichier\n"), 0o600)
	t.Setenv("FD_TEST_D", "env-reel")
	os.Unsetenv("FD_TEST_A")
	os.Unsetenv("FD_TEST_B")
	t.Cleanup(func() { os.Unsetenv("FD_TEST_A"); os.Unsetenv("FD_TEST_B") })

	if err := LoadDotEnv(p); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("FD_TEST_A") != "un" || os.Getenv("FD_TEST_B") != "deux mots" {
		t.Fatalf("valeurs mal lues: %q %q", os.Getenv("FD_TEST_A"), os.Getenv("FD_TEST_B"))
	}
	if os.Getenv("FD_TEST_D") != "env-reel" {
		t.Fatal("l'environnement réel doit rester prioritaire")
	}
	if err := LoadDotEnv(filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Fatalf("fichier absent doit être ignoré: %v", err)
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "127.0.0.1:8081" || c.MaxTracks != 50 || c.MaxTrackDuration != 20*time.Minute || c.MaxQueued != 2 {
		t.Fatalf("valeurs par défaut inattendues : %+v", c)
	}
	if strings.Join(c.AllowedRoles, ",") != "admin,volunteer" {
		t.Fatalf("rôles par défaut : %v", c.AllowedRoles)
	}
	if c.MaxJobBytes != 2048<<20 {
		t.Fatalf("taille max : %d", c.MaxJobBytes)
	}
}

func TestDevUserRequiresLoopback(t *testing.T) {
	t.Setenv("FAMILY_DL_DEV_USER", "dev:admin")
	t.Setenv("FAMILY_DL_ADDR", ":8081")
	if _, err := Load(); err == nil {
		t.Fatal("FAMILY_DL_DEV_USER doit être refusé sur toutes les interfaces")
	}
	t.Setenv("FAMILY_DL_ADDR", "0.0.0.0:8081")
	if _, err := Load(); err == nil {
		t.Fatal("FAMILY_DL_DEV_USER doit être refusé sur 0.0.0.0")
	}
	t.Setenv("FAMILY_DL_ADDR", "127.0.0.1:8081")
	if _, err := Load(); err != nil {
		t.Fatalf("boucle locale acceptée : %v", err)
	}
	t.Setenv("FAMILY_DL_ADDR", "[::1]:8081")
	if _, err := Load(); err != nil {
		t.Fatalf("::1 accepté : %v", err)
	}
}

func TestInvalidValues(t *testing.T) {
	t.Setenv("FAMILY_DL_MAX_TRACKS", "beaucoup")
	t.Setenv("FAMILY_DL_ALLOWED_ORIGIN", "dl.familybass.com")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "FAMILY_DL_MAX_TRACKS") || !strings.Contains(err.Error(), "FAMILY_DL_ALLOWED_ORIGIN") {
		t.Fatalf("erreurs attendues, reçu %v", err)
	}
}
