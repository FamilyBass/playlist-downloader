// Package downloader pilote yt-dlp (analyse, téléchargement de la piste audio)
// et ffmpeg (conversion WAV) derrière l'interface Tool, remplaçable par une
// implémentation factice dans les tests (aucun accès réseau).
package downloader

import (
	"context"
	"errors"
	"time"
)

// Entry : un morceau d'une playlist (ou le titre unique analysé).
type Entry struct {
	Index       int     `json:"index"` // position dans la playlist (à partir de 1)
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Artist      string  `json:"artist"`
	Duration    float64 `json:"duration"` // secondes, 0 = inconnue
	Thumbnail   string  `json:"thumbnail,omitempty"`
	Live        bool    `json:"live"`
	Unavailable string  `json:"unavailable,omitempty"` // raison si le morceau est inutilisable
	URL         string  `json:"-"`                     // URL validée du morceau (jamais exposée)
}

// Inspection : résultat de l'analyse d'une URL.
type Inspection struct {
	Title      string
	IsPlaylist bool
	Truncated  bool // playlist plus longue que la limite : seuls les premiers morceaux sont gardés
	Entries    []Entry
}

// Format de sortie WAV.
type Format struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	SampleRate     int    `json:"sample_rate"`
	Codec          string `json:"-"`
	BytesPerSecond int    `json:"bytes_per_second"`
}

var formats = []Format{
	{ID: "wav16", Label: "WAV 16 bits · 44,1 kHz (standard)", SampleRate: 44100, Codec: "pcm_s16le", BytesPerSecond: 44100 * 2 * 2},
	{ID: "wav24", Label: "WAV 24 bits · 48 kHz", SampleRate: 48000, Codec: "pcm_s24le", BytesPerSecond: 48000 * 3 * 2},
}

// Formats renvoie les formats proposés (le premier est le format par défaut).
func Formats() []Format { return append([]Format(nil), formats...) }

func FormatByID(id string) (Format, bool) {
	if id == "" {
		return formats[0], true
	}
	for _, f := range formats {
		if f.ID == id {
			return f, true
		}
	}
	return Format{}, false
}

// Meta : métadonnées écrites dans le WAV (étiquettes RIFF INFO et ID3).
// Champs vides = inconnus (non écrits). Cover : image de la pochette
// téléchargée (chemin local, dans le dossier de la tâche), vide si aucune.
type Meta struct {
	Title, Artist, Album, Genre, Year, Track, Comment string
	Cover                                             string
}

// Fetched : piste audio téléchargée et informations complètes du morceau
// (l'analyse rapide d'une playlist SoundCloud ne donne pas les titres).
type Fetched struct {
	Path     string
	Meta     Meta
	Duration float64 // secondes, 0 = inconnue
}

// Tool : opérations externes. progress reçoit une fraction entre 0 et 1.
type Tool interface {
	Inspect(ctx context.Context, url string, maxEntries int) (*Inspection, error)
	Fetch(ctx context.Context, url, dir, base string, maxDuration time.Duration, progress func(float64)) (Fetched, error)
	Convert(ctx context.Context, src, dst string, f Format, m Meta, duration float64, progress func(float64)) error
}

// UserError : erreur présentable à l'utilisateur (Msg) ; Detail ne sort que
// dans les journaux du serveur.
type UserError struct {
	Msg    string
	Detail string
}

func (e *UserError) Error() string { return e.Msg }

// Message renvoie le texte présentable d'une erreur quelconque.
func Message(err error) string {
	var ue *UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	if errors.Is(err, context.Canceled) {
		return "annulé"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "délai dépassé"
	}
	return "erreur inattendue"
}
