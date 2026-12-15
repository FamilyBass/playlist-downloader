// Package downloadertest fournit un faux downloader.Tool pour les tests
// (aucun processus, aucun réseau).
package downloadertest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"playlist-downloader/internal/downloader"
)

type Tool struct {
	mu         sync.Mutex
	Inspection *downloader.Inspection
	InspectErr error
	FailFetch  map[string]error // URL du morceau -> erreur
	Size       int64            // taille des WAV produits (défaut 1000 octets)
	Block      chan struct{}    // si non nil, Fetch attend sa fermeture (ou l'annulation)
	Started    chan string      // si non nil, reçoit l'URL de chaque Fetch lancé
	fetched    []string
	inspected  int
}

// Playlist construit une analyse de n morceaux YouTube de durée donnée.
func Playlist(n int, duration float64) *downloader.Inspection {
	ins := &downloader.Inspection{Title: "Ma playlist", IsPlaylist: true}
	for i := 1; i <= n; i++ {
		ins.Entries = append(ins.Entries, downloader.Entry{
			Index: i, ID: fmt.Sprintf("vid%08d", i), Title: fmt.Sprintf("Titre %d", i), Artist: "Artiste",
			Duration: duration, URL: fmt.Sprintf("https://www.youtube.com/watch?v=vid%08d", i),
		})
	}
	return ins
}

func (t *Tool) Fetched() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.fetched...)
}

func (t *Tool) Inspected() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.inspected
}

func (t *Tool) Inspect(ctx context.Context, url string, maxEntries int) (*downloader.Inspection, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.inspected++
	if t.InspectErr != nil {
		return nil, t.InspectErr
	}
	cp := *t.Inspection
	cp.Entries = append([]downloader.Entry(nil), t.Inspection.Entries...)
	return &cp, nil
}

func (t *Tool) Fetch(ctx context.Context, url, dir, base string, maxDuration time.Duration, progress func(float64)) (string, error) {
	t.mu.Lock()
	t.fetched = append(t.fetched, url)
	block, started, fail := t.Block, t.Started, t.FailFetch[url]
	t.mu.Unlock()
	if started != nil {
		select {
		case started <- url:
		default:
		}
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if fail != nil {
		return "", fail
	}
	path := filepath.Join(dir, base+".src.webm")
	if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
		return "", err
	}
	progress(0.5)
	progress(1)
	return path, nil
}

func (t *Tool) Convert(ctx context.Context, src, dst string, f downloader.Format, m downloader.Meta, duration float64, progress func(float64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	size := t.Size
	t.mu.Unlock()
	if size <= 0 {
		size = 1000
	}
	if err := os.WriteFile(dst, make([]byte, size), 0o600); err != nil {
		return err
	}
	progress(1)
	return nil
}
