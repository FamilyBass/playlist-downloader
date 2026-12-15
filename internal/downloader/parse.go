package downloader

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"playlist-downloader/internal/validate"
)

// Décodage tolérant : un champ de type inattendu ne fait jamais échouer
// l'analyse (yt-dlp change régulièrement le contenu de son JSON).

type flexString string

func (s *flexString) UnmarshalJSON(b []byte) error {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return nil
	}
	switch x := v.(type) {
	case string:
		*s = flexString(x)
	case float64:
		*s = flexString(strconv.FormatFloat(x, 'f', -1, 64))
	}
	return nil
}

type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		*f = flexFloat(x)
	case string:
		if n, err := strconv.ParseFloat(x, 64); err == nil {
			*f = flexFloat(n)
		}
	}
	return nil
}

type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	var v any
	if json.Unmarshal(b, &v) == nil {
		x, _ := v.(bool)
		*f = flexBool(x)
	}
	return nil
}

type flexStrings []string

func (s *flexStrings) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	for _, r := range raw {
		var x flexString
		_ = x.UnmarshalJSON(r)
		if x != "" {
			*s = append(*s, string(x))
		}
	}
	return nil
}

type rawThumb struct {
	URL   flexString `json:"url"`
	Width flexFloat  `json:"width"`
}

type rawThumbs []rawThumb

func (t *rawThumbs) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	for _, r := range raw {
		var th rawThumb
		if json.Unmarshal(r, &th) == nil && th.URL != "" {
			*t = append(*t, th)
		}
	}
	return nil
}

type rawInfo struct {
	Type       flexString        `json:"_type"`
	ID         flexString        `json:"id"`
	Title      flexString        `json:"title"`
	URL        flexString        `json:"url"`
	WebpageURL flexString        `json:"webpage_url"`
	Duration   flexFloat         `json:"duration"`
	Artist     flexString        `json:"artist"`
	Artists    flexStrings       `json:"artists"`
	Creator    flexString        `json:"creator"`
	Uploader   flexString        `json:"uploader"`
	Channel    flexString        `json:"channel"`
	Thumbnail  flexString        `json:"thumbnail"`
	Thumbnails rawThumbs         `json:"thumbnails"`
	LiveStatus flexString        `json:"live_status"`
	IsLive     flexBool          `json:"is_live"`
	Entries    []json.RawMessage `json:"entries"`
}

var youtubeID = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// ParseInspection lit la sortie de `yt-dlp --flat-playlist -J`. inputURL est
// l'URL (validée) analysée, utilisée pour un titre unique sans webpage_url.
func ParseInspection(data []byte, inputURL string, maxEntries int) (*Inspection, error) {
	var root rawInfo
	if err := json.Unmarshal(bytes.TrimSpace(data), &root); err != nil {
		return nil, errors.New("réponse de yt-dlp illisible")
	}
	ins := &Inspection{Title: strings.TrimSpace(string(root.Title))}

	if root.Entries == nil && root.Type != "playlist" {
		e := toEntry(root, 1)
		if e.URL == "" && e.Unavailable == "" {
			if u, _, err := validate.EntryURL(inputURL); err == nil {
				e.URL = u
			}
		}
		if e.URL == "" && e.Unavailable == "" {
			e.Unavailable = "adresse du morceau introuvable"
		}
		ins.Entries = []Entry{e}
		return ins, nil
	}

	ins.IsPlaylist = true
	idx := 0
	for _, raw := range root.Entries {
		idx++
		var ri rawInfo
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &ri) != nil {
			ins.Entries = append(ins.Entries, Entry{Index: idx, Title: "Morceau indisponible", Unavailable: "indisponible"})
		} else {
			// Les playlists imbriquées (onglets d'une chaîne) ne sont pas suivies.
			e := toEntry(ri, idx)
			if ri.Type == "playlist" || len(ri.Entries) > 0 {
				e.Unavailable = "sous-playlist non prise en charge"
			}
			ins.Entries = append(ins.Entries, e)
		}
		if maxEntries > 0 && len(ins.Entries) > maxEntries {
			ins.Entries = ins.Entries[:maxEntries]
			ins.Truncated = true
			break
		}
	}
	if ins.Title == "" {
		ins.Title = "Playlist"
	}
	return ins, nil
}

func toEntry(ri rawInfo, idx int) Entry {
	e := Entry{
		Index:    idx,
		ID:       strings.TrimSpace(string(ri.ID)),
		Title:    oneLine(string(ri.Title)),
		Duration: float64(ri.Duration),
		Live:     bool(ri.IsLive) || ri.LiveStatus == "is_live" || ri.LiveStatus == "is_upcoming",
	}
	if e.Duration < 0 {
		e.Duration = 0
	}
	switch {
	case ri.Artist != "":
		e.Artist = string(ri.Artist)
	case len(ri.Artists) > 0:
		e.Artist = strings.Join(ri.Artists, ", ")
	case ri.Creator != "":
		e.Artist = string(ri.Creator)
	case ri.Uploader != "":
		e.Artist = string(ri.Uploader)
	default:
		e.Artist = string(ri.Channel)
	}
	e.Artist = oneLine(e.Artist)
	e.Thumbnail = pickThumbnail(ri)

	switch e.Title {
	case "[Private video]", "[Deleted video]", "[Unavailable video]":
		e.Unavailable = "vidéo privée ou supprimée"
	}
	if e.Title == "" {
		e.Title = "Sans titre"
	}
	if e.Live {
		e.Unavailable = "direct ou première : non pris en charge"
	}

	for _, cand := range []string{string(ri.URL), string(ri.WebpageURL)} {
		if u, _, err := validate.EntryURL(cand); err == nil {
			e.URL = u
			break
		}
	}
	if e.URL == "" && youtubeID.MatchString(e.ID) && (ri.URL == "" || ri.URL == ri.ID) {
		e.URL = "https://www.youtube.com/watch?v=" + e.ID
	}
	if e.URL == "" && e.Unavailable == "" && (ri.URL != "" || ri.WebpageURL != "") {
		e.Unavailable = "adresse du morceau non reconnue"
	}
	return e
}

// pickThumbnail choisit une petite miniature (≥ 120 px de large si possible).
func pickThumbnail(ri rawInfo) string {
	best, bestW := "", 0.0
	for _, th := range ri.Thumbnails {
		u := validate.ThumbnailURL(string(th.URL))
		if u == "" {
			continue
		}
		w := float64(th.Width)
		switch {
		case best == "":
			best, bestW = u, w
		case w >= 120 && (bestW < 120 || w < bestW):
			best, bestW = u, w
		case bestW < 120 && w > bestW:
			best, bestW = u, w
		}
	}
	if best == "" {
		best = validate.ThumbnailURL(string(ri.Thumbnail))
	}
	return best
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
