// Package audit tient un journal minimal des téléchargements (id utilisateur,
// date, hôte de l'URL, nombre de morceaux), un fichier par jour, purgé après
// la durée de conservation. Il sert à repérer un usage abusif, rien de plus.
package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Entry struct {
	Time   time.Time `json:"time"`
	UserID int64     `json:"user_id"`
	Host   string    `json:"host"`
	Tracks int       `json:"tracks"`
}

type Log struct {
	Dir       string
	Retention time.Duration
	now       func() time.Time
	mu        sync.Mutex
}

func New(dir string, retention time.Duration) *Log {
	return &Log{Dir: dir, Retention: retention, now: time.Now}
}

const prefix, suffix = "audit-", ".jsonl"

func (l *Log) Record(userID int64, host string, tracks int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.Dir, 0o700); err != nil {
		return err
	}
	now := l.now().UTC()
	name := filepath.Join(l.Dir, prefix+now.Format("2006-01-02")+suffix)
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewEncoder(f).Encode(Entry{Time: now, UserID: userID, Host: host, Tracks: tracks})
}

// Purge supprime les journaux plus anciens que la durée de conservation.
func (l *Log) Purge() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	entries, err := os.ReadDir(l.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	limit := l.now().UTC().Add(-l.Retention).Truncate(24 * time.Hour)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		day, err := time.Parse("2006-01-02", strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix))
		if err == nil && day.Before(limit) {
			_ = os.Remove(filepath.Join(l.Dir, name))
		}
	}
	return nil
}
