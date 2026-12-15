package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordAndPurge(t *testing.T) {
	dir := t.TempDir()
	l := New(dir, 30*24*time.Hour)
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }

	if err := l.Record(12, "www.youtube.com", 7); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "audit-2026-03-01.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"user_id":12`) || !strings.Contains(string(b), `"host":"www.youtube.com"`) || !strings.Contains(string(b), `"tracks":7`) {
		t.Fatalf("ligne : %s", b)
	}

	os.WriteFile(filepath.Join(dir, "audit-2026-01-15.jsonl"), []byte("{}\n"), 0o600) // > 30 jours
	os.WriteFile(filepath.Join(dir, "audit-2026-02-10.jsonl"), []byte("{}\n"), 0o600) // < 30 jours
	os.WriteFile(filepath.Join(dir, "autre.txt"), []byte("x"), 0o600)
	if err := l.Purge(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"audit-2026-01-15.jsonl": false,
		"audit-2026-02-10.jsonl": true,
		"audit-2026-03-01.jsonl": true,
		"autre.txt":              true,
	} {
		_, err := os.Stat(filepath.Join(dir, name))
		if (err == nil) != want {
			t.Errorf("%s : présent=%v, attendu %v", name, err == nil, want)
		}
	}
}
