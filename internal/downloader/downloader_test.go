package downloader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Le binaire de test sert lui-même de faux yt-dlp / ffmpeg (variable
// FAKE_TOOL) : on teste les vrais appels de processus sans réseau.
func TestMain(m *testing.M) {
	if mode := os.Getenv("FAKE_TOOL"); mode != "" {
		os.Exit(fakeTool(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func fakeTool(mode string, args []string) int {
	switch {
	case slices.Contains(args, "-progress"): // ffmpeg
		if mode == "ffmpeg-fail" {
			fmt.Fprintln(os.Stderr, "Invalid data found when processing input")
			return 1
		}
		dst := strings.TrimPrefix(args[len(args)-1], "file:")
		os.WriteFile(dst, []byte("RIFF....WAVEfmt "), 0o600)
		fmt.Println("out_time_us=1000000")
		fmt.Println("progress=end")
		return 0
	case slices.Contains(args, "-J"): // analyse
		if mode == "private" {
			fmt.Fprintln(os.Stderr, "ERROR: [youtube] aaaaaaaaaaa: Private video. Sign in if you've been granted access to this video")
			return 1
		}
		data, _ := os.ReadFile(os.Getenv("FAKE_JSON"))
		os.Stdout.Write(data)
		return 0
	default: // téléchargement
		switch mode {
		case "filtered":
			return 0
		case "sleep":
			time.Sleep(30 * time.Second)
			return 0
		case "bot":
			fmt.Fprintln(os.Stderr, "ERROR: [youtube] x: Sign in to confirm you're not a bot.")
			return 1
		case "escape":
			fmt.Println("FILE " + filepath.Join(os.TempDir(), "ailleurs.webm"))
			return 0
		}
		tpl := argAfter(args, "-o")
		path := strings.ReplaceAll(strings.Replace(tpl, "%(ext)s", "webm", 1), "%%", "%")
		os.WriteFile(path, []byte("audio"), 0o600)
		fmt.Println("PROG 50 NA 100")
		fmt.Println("PROG 100 100 NA")
		fmt.Println("FILE " + path)
		return 0
	}
}

func fake(t *testing.T, mode string) *Exec {
	t.Helper()
	t.Setenv("FAKE_TOOL", mode)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &Exec{YtDlp: self, Ffmpeg: self}
}

func TestArgsNeverLetURLBeAnOption(t *testing.T) {
	x := &Exec{Cookies: "/etc/pd/cookies.txt", JSRuntimes: "deno"}
	url := "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	for name, args := range map[string][]string{
		"inspect": x.InspectArgs(url, 50),
		"fetch":   x.FetchArgs(url, "/w/job", "01", 20*time.Minute),
	} {
		if args[len(args)-1] != url || args[len(args)-2] != "--" {
			t.Errorf("%s : l'URL doit suivre \"--\" en dernier : %v", name, args)
		}
		for _, want := range []string{"--ignore-config", "--no-exec", "--cookies", "--js-runtimes"} {
			if !slices.Contains(args, want) {
				t.Errorf("%s : %s manquant", name, want)
			}
		}
	}
	if got := argAfter(x.InspectArgs(url, 50), "--playlist-end"); got != "51" {
		t.Errorf("--playlist-end : %q", got)
	}
	if got := argAfter(x.FetchArgs(url, "/w/100%", "01", 20*time.Minute), "-o"); !strings.Contains(got, "100%%") {
		t.Errorf("le %% du chemin doit être échappé : %q", got)
	}
	if got := argAfter(x.FetchArgs(url, "/w", "01", 20*time.Minute), "--match-filter"); got != "!is_live & duration <=? 1200" {
		t.Errorf("--match-filter : %q", got)
	}
	conv := x.ConvertArgs("/w/01.src.webm", "/w/01.wav", formats[0], Meta{Title: "a\nb", Artist: "c"})
	if argAfter(conv, "-i") != "file:/w/01.src.webm" || conv[len(conv)-1] != "file:/w/01.wav" {
		t.Errorf("ffmpeg : chemins mal passés : %v", conv)
	}
	if !slices.Contains(conv, "title=a b") || argAfter(conv, "-threads") != "1" {
		t.Errorf("ffmpeg : métadonnées ou threads : %v", conv)
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseYouTubePlaylist(t *testing.T) {
	ins, err := ParseInspection(readFixture(t, "youtube_playlist.json"), "https://www.youtube.com/playlist?list=PLxyz", 50)
	if err != nil {
		t.Fatal(err)
	}
	if !ins.IsPlaylist || ins.Title != "Mix Family Bass" || len(ins.Entries) != 7 || ins.Truncated {
		t.Fatalf("inspection : %+v", ins)
	}
	e := ins.Entries
	if e[0].Index != 1 || e[0].Title != "Titre Un" || e[0].Artist != "Chaîne A" || e[0].Duration != 212 ||
		e[0].URL != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" || !strings.Contains(e[0].Thumbnail, "sqp=x") || e[0].Unavailable != "" {
		t.Errorf("entrée 1 : %+v", e[0])
	}
	if e[1].Unavailable == "" {
		t.Error("vidéo privée marquée indisponible")
	}
	if e[2].Duration != 10800 || e[2].Unavailable != "" {
		t.Errorf("entrée 3 (la durée est contrôlée plus tard) : %+v", e[2])
	}
	if !e[3].Live || e[3].Unavailable == "" {
		t.Errorf("direct refusé : %+v", e[3])
	}
	if e[4].URL != "" || e[4].Unavailable == "" || e[4].Duration != 180 {
		t.Errorf("URL piégée refusée, durée texte lue : %+v", e[4])
	}
	if e[5].Title != "Titre sur deux lignes" || e[5].Artist != "X, Y" || e[5].Thumbnail != "" {
		t.Errorf("entrée 6 : %+v", e[5])
	}
	if e[6].Index != 7 || e[6].Unavailable == "" {
		t.Errorf("entrée nulle : %+v", e[6])
	}
}

func TestParseTruncated(t *testing.T) {
	ins, err := ParseInspection(readFixture(t, "youtube_playlist.json"), "", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(ins.Entries) != 3 || !ins.Truncated {
		t.Fatalf("attendu 3 entrées tronquées, reçu %d (%v)", len(ins.Entries), ins.Truncated)
	}
}

func TestParseSoundCloud(t *testing.T) {
	ins, err := ParseInspection(readFixture(t, "soundcloud_set.json"), "https://soundcloud.com/a/sets/b", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(ins.Entries) != 2 {
		t.Fatalf("%+v", ins)
	}
	if ins.Entries[0].URL != "https://api.soundcloud.com/tracks/1001" || ins.Entries[0].Artist != "Artiste SC" || ins.Entries[0].Thumbnail == "" {
		t.Errorf("entrée SC 1 : %+v", ins.Entries[0])
	}
	if ins.Entries[1].URL != "https://soundcloud.com/artiste/morceau-2" || ins.Entries[1].Title != "Sans titre" {
		t.Errorf("entrée SC 2 : %+v", ins.Entries[1])
	}
}

func TestParseSingleVideo(t *testing.T) {
	ins, err := ParseInspection(readFixture(t, "youtube_video.json"), "https://youtu.be/dQw4w9WgXcQ", 50)
	if err != nil {
		t.Fatal(err)
	}
	if ins.IsPlaylist || len(ins.Entries) != 1 {
		t.Fatalf("%+v", ins)
	}
	e := ins.Entries[0]
	// L'URL du flux (googlevideo) est ignorée au profit de webpage_url.
	if e.URL != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" || e.Duration != 213 || e.Unavailable != "" {
		t.Errorf("%+v", e)
	}
}

func TestParseGarbage(t *testing.T) {
	if _, err := ParseInspection([]byte("<html>"), "", 50); err == nil {
		t.Fatal("JSON invalide refusé")
	}
}

func TestParseProgress(t *testing.T) {
	cases := map[string]float64{
		"PROG 50 100 NA":   0.5,
		"PROG 50 NA 200":   0.25,
		"PROG 300 100 NA":  1,
		"PROG 10 NA NA":    -1,
		"PROG NA 100 NA":   -1,
		"autre chose":      -1,
		"PROG 1.5e3 3e3 x": 0.5,
	}
	for in, want := range cases {
		got, ok := ParseProgress(in)
		if (want < 0 && ok) || (want >= 0 && (!ok || got != want)) {
			t.Errorf("%q : %v %v", in, got, ok)
		}
	}
}

func TestInspectWithFakeProcess(t *testing.T) {
	x := fake(t, "ok")
	t.Setenv("FAKE_JSON", filepath.Join("testdata", "youtube_playlist.json"))
	ins, err := x.Inspect(context.Background(), "https://www.youtube.com/playlist?list=PLxyz", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(ins.Entries) != 7 {
		t.Fatalf("%d entrées", len(ins.Entries))
	}
}

func TestInspectErrorIsClassified(t *testing.T) {
	x := fake(t, "private")
	_, err := x.Inspect(context.Background(), "https://www.youtube.com/watch?v=aaaaaaaaaaa", 50)
	if Message(err) != "Vidéo privée" {
		t.Fatalf("message : %q (%v)", Message(err), err)
	}
}

func TestFetchAndConvertWithFakeProcess(t *testing.T) {
	x := fake(t, "ok")
	dir := t.TempDir()
	var steps []float64
	src, err := x.Fetch(context.Background(), "https://www.youtube.com/watch?v=dQw4w9WgXcQ", dir, "01", 20*time.Minute, func(p float64) { steps = append(steps, p) })
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(src) != dir || !strings.HasSuffix(src, "01.src.webm") {
		t.Fatalf("fichier source : %s", src)
	}
	if len(steps) < 2 || steps[0] != 0.5 || steps[len(steps)-1] != 1 {
		t.Fatalf("progression : %v", steps)
	}
	dst := filepath.Join(dir, "01.wav")
	var conv []float64
	if err := x.Convert(context.Background(), src, dst, formats[0], Meta{Title: "t"}, 2, func(p float64) { conv = append(conv, p) }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatal(err)
	}
	if len(conv) != 1 || conv[0] != 0.5 {
		t.Fatalf("progression conversion : %v", conv)
	}
}

func TestFetchFailures(t *testing.T) {
	cases := map[string]string{
		"filtered": "Morceau ignoré : trop long, en direct ou trop volumineux",
		"bot":      "YouTube demande une vérification anti-robot",
		"escape":   "Échec du téléchargement",
	}
	for mode, want := range cases {
		x := fake(t, mode)
		_, err := x.Fetch(context.Background(), "https://www.youtube.com/watch?v=dQw4w9WgXcQ", t.TempDir(), "01", time.Minute, nil)
		if !strings.HasPrefix(Message(err), want) {
			t.Errorf("%s : message %q", mode, Message(err))
		}
	}
}

func TestConvertFailureRemovesOutput(t *testing.T) {
	x := fake(t, "ffmpeg-fail")
	dir := t.TempDir()
	dst := filepath.Join(dir, "01.wav")
	os.WriteFile(dst, []byte("partiel"), 0o600)
	err := x.Convert(context.Background(), filepath.Join(dir, "x"), dst, formats[0], Meta{}, 1, nil)
	if Message(err) != "Échec de la conversion en WAV" {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("un WAV partiel doit être supprimé")
	}
}

func TestFetchCancel(t *testing.T) {
	x := fake(t, "sleep")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := x.Fetch(ctx, "https://www.youtube.com/watch?v=dQw4w9WgXcQ", t.TempDir(), "01", time.Minute, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("attendu annulation, reçu %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("l'annulation doit tuer le processus rapidement")
	}
}

func TestMissingBinary(t *testing.T) {
	x := &Exec{YtDlp: filepath.Join(t.TempDir(), "absent")}
	_, err := x.Inspect(context.Background(), "https://www.youtube.com/watch?v=dQw4w9WgXcQ", 1)
	if !strings.HasPrefix(Message(err), "Outil indisponible") {
		t.Fatalf("%v", err)
	}
}

func TestFormats(t *testing.T) {
	if f, ok := FormatByID(""); !ok || f.ID != "wav16" {
		t.Fatal("format par défaut : wav16")
	}
	if f, ok := FormatByID("wav24"); !ok || f.SampleRate != 48000 || f.Codec != "pcm_s24le" {
		t.Fatal("wav24")
	}
	if _, ok := FormatByID("mp3"); ok {
		t.Fatal("format inconnu refusé")
	}
}
