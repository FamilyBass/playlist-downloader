package downloader

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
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
	case slices.Contains(args, "-frames:v"): // ffmpeg : pochette
		if mode == "cover-fail" {
			return 1
		}
		os.WriteFile(strings.TrimPrefix(args[len(args)-1], "file:"), []byte("\xFF\xD8\xFFjpeg"), 0o600)
		return 0
	case slices.Contains(args, "-progress"): // ffmpeg
		if mode == "ffmpeg-fail" {
			fmt.Fprintln(os.Stderr, "Invalid data found when processing input")
			return 1
		}
		dst := strings.TrimPrefix(args[len(args)-1], "file:")
		os.WriteFile(dst, []byte("RIFF\x04\x00\x00\x00WAVE"), 0o600)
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
		if slices.Contains(args, "--write-thumbnail") {
			os.WriteFile(strings.Replace(path, ".src.webm", ".cover.webp", 1), []byte("RIFFwebp"), 0o600)
		}
		fmt.Println("PROG 50 NA 100")
		fmt.Println("PROG 100 100 NA")
		fmt.Println("FILE " + path)
		fmt.Println(`META {"title":"Dub échelle","uploader":"Sélecta B","genres":["Dub","Roots"],"upload_date":"20240102","duration":181.5,"webpage_url":"https://soundcloud.com/selecta-b/dub-echelle"}`)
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
	if fa := x.FetchArgs(url, "/w", "01", time.Minute); !slices.Contains(fa, "--write-thumbnail") || !slices.Contains(fa, "thumbnail:"+filepath.Join("/w", "01")+".cover.%(ext)s") {
		t.Errorf("pochette : %v", fa)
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
	conv := x.ConvertArgs("/w/01.src.webm", "/w/01.wav", formats[0], Meta{Title: "a\nb", Artist: "c", Album: "Set", Track: "3"})
	if argAfter(conv, "-i") != "file:/w/01.src.webm" || conv[len(conv)-1] != "file:/w/01.wav" {
		t.Errorf("ffmpeg : chemins mal passés : %v", conv)
	}
	if !slices.Contains(conv, "title=a b") || !slices.Contains(conv, "album=Set") || !slices.Contains(conv, "track=3") ||
		slices.Contains(conv, "genre=") || argAfter(conv, "-threads") != "1" {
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
	// Sans titre dans l'analyse rapide : titre provisoire tiré de l'adresse.
	if ins.Entries[1].URL != "https://soundcloud.com/artiste/morceau-2" || ins.Entries[1].Title != "Morceau 2" || ins.Entries[1].Artist != "Artiste" {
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
	got, err := x.Fetch(context.Background(), "https://www.youtube.com/watch?v=dQw4w9WgXcQ", dir, "01", 20*time.Minute, func(p float64) { steps = append(steps, p) })
	if err != nil {
		t.Fatal(err)
	}
	src := got.Path
	want := Meta{Title: "Dub échelle", Artist: "Sélecta B", Genre: "Dub, Roots", Year: "2024", Comment: "https://soundcloud.com/selecta-b/dub-echelle"}
	if got.Meta.Cover != filepath.Join(dir, "01.cover.webp") {
		t.Fatalf("pochette : %q", got.Meta.Cover)
	}
	cover := got.Meta.Cover
	got.Meta.Cover = ""
	if got.Meta != want || got.Duration != 181.5 {
		t.Fatalf("informations du morceau : %+v %v", got.Meta, got.Duration)
	}
	if filepath.Dir(src) != dir || !strings.HasSuffix(src, "01.src.webm") {
		t.Fatalf("fichier source : %s", src)
	}
	if len(steps) < 2 || steps[0] != 0.5 || steps[len(steps)-1] != 1 {
		t.Fatalf("progression : %v", steps)
	}
	dst := filepath.Join(dir, "01.wav")
	var conv []float64
	if err := x.Convert(context.Background(), src, dst, formats[0], Meta{Title: "t", Cover: cover}, 2, func(p float64) { conv = append(conv, p) }); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || !bytes.Contains(b, []byte("id3 ")) || !bytes.Contains(b, []byte("APIC\x00\x00\x00\x15\x00\x00\x00image/jpeg\x00\x03\x00\xFF\xD8\xFFjpeg")) {
		t.Fatalf("WAV étiqueté avec pochette : %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "01.cover*")); len(left) != 0 {
		t.Fatalf("fichiers de pochette supprimés : %v", left)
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

func TestParseMeta(t *testing.T) {
	m, d := ParseMeta([]byte(`{"title":"Artiste - Chanson (Official Video)","track":"Chanson","track_number":4,"album":"Disque","artists":["A","B"],"channel":"Chaîne","release_date":"19990101","duration":"200","webpage_url":"https://www.youtube.com/watch?v=dQw4w9WgXcQ"}`))
	if m.Title != "Chanson" || m.Artist != "A, B" || m.Album != "Disque" || m.Track != "4" || m.Year != "1999" || d != 200 || m.Comment != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" {
		t.Fatalf("YouTube Music : %+v %v", m, d)
	}
	m, _ = ParseMeta([]byte(`{"title":"x","webpage_url":"https://evil.tld/","upload_date":"NA","uploader":"` + strings.Repeat("é", 300) + `"}`))
	if m.Comment != "" || m.Year != "" || len(m.Artist) > 200 || !utf8.ValidString(m.Artist) {
		t.Fatalf("valeurs externes bornées : %+v", m)
	}
	if m, _ := ParseMeta([]byte("NA")); m != (Meta{}) {
		t.Fatal("sortie illisible ignorée")
	}
}

func TestSoundCloudSlug(t *testing.T) {
	for in, want := range map[string][2]string{
		"https://soundcloud.com/dj-a/mon_super-dub":    {"Mon super dub", "Dj a"},
		"https://soundcloud.com/dj-a/sets/la-playlist": {"", ""},
		"https://api.soundcloud.com/tracks/123":        {"", ""},
	} {
		if title, artist := soundCloudSlug(in); title != want[0] || artist != want[1] {
			t.Errorf("%s : %q %q", in, title, artist)
		}
	}
}

// tinyWAV : en-tête RIFF + bloc fmt + bloc data.
func tinyWAV(t *testing.T, dataLen int) string {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(4+8+16+8+dataLen))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(2), uint32(44100), uint32(176400), uint16(4), uint16(16)} {
		binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(dataLen))
	b.Write(make([]byte, dataLen))
	p := filepath.Join(t.TempDir(), "t.wav")
	os.WriteFile(p, b.Bytes(), 0o600)
	return p
}

// riffChunks lit les blocs d'un WAV en vérifiant la taille RIFF déclarée.
func riffChunks(t *testing.T, path string) map[string][]byte {
	t.Helper()
	b, _ := os.ReadFile(path)
	if string(b[:4]) != "RIFF" || int(binary.LittleEndian.Uint32(b[4:8])) != len(b)-8 {
		t.Fatalf("taille RIFF incohérente : %d pour %d octets", binary.LittleEndian.Uint32(b[4:8]), len(b))
	}
	out := map[string][]byte{}
	for i := 12; i+8 <= len(b); {
		id, n := string(b[i:i+4]), int(binary.LittleEndian.Uint32(b[i+4:i+8]))
		out[id] = b[i+8 : i+8+n]
		i += 8 + n + n%2
	}
	return out
}

func TestAppendID3(t *testing.T) {
	for _, dataLen := range []int{100, 101} { // taille impaire : octet de bourrage
		p := tinyWAV(t, dataLen)
		m := Meta{Title: "Dub échelle ☮", Artist: "Sélecta B", Album: "Set", Genre: "Dub", Year: "2024", Track: "3", Comment: "https://soundcloud.com/a/b"}
		if err := AppendID3(p, m, []byte("\xFF\xD8img")); err != nil {
			t.Fatal(err)
		}
		c := riffChunks(t, p)
		if len(c["data"]) != dataLen || len(c["fmt "]) != 16 {
			t.Fatal("blocs audio intacts")
		}
		tag := c["id3 "]
		if !bytes.HasPrefix(tag, []byte("ID3\x03\x00\x00")) {
			t.Fatalf("étiquette ID3v2.3 attendue : %q", tag[:min(10, len(tag))])
		}
		size := int(tag[6])<<21 | int(tag[7])<<14 | int(tag[8])<<7 | int(tag[9])
		if size != len(tag)-10 {
			t.Fatalf("taille ID3 : %d pour %d", size, len(tag)-10)
		}
		frames := map[string][]byte{}
		for i := 10; i+10 <= len(tag); {
			n := int(binary.BigEndian.Uint32(tag[i+4 : i+8]))
			frames[string(tag[i:i+4])] = tag[i+10 : i+10+n]
			i += 10 + n
		}
		// Titre hors Latin-1 : UTF-16 avec BOM.
		utf := []byte{1, 0xFF, 0xFE}
		for _, u := range utf16.Encode([]rune(m.Title)) {
			utf = append(utf, byte(u), byte(u>>8))
		}
		if !bytes.Equal(frames["TIT2"], utf) {
			t.Errorf("TIT2 : %v", frames["TIT2"])
		}
		if !bytes.Equal(frames["TPE1"], []byte("\x00S\xe9lecta B")) {
			t.Errorf("TPE1 en Latin-1 : %q", frames["TPE1"])
		}
		for id, want := range map[string]string{"TALB": "Set", "TCON": "Dub", "TYER": "2024", "TRCK": "3"} {
			if string(frames[id]) != "\x00"+want {
				t.Errorf("%s : %q", id, frames[id])
			}
		}
		if string(frames["COMM"]) != "\x00fra\x00https://soundcloud.com/a/b" {
			t.Errorf("COMM : %q", frames["COMM"])
		}
		if string(frames["APIC"]) != "\x00image/jpeg\x00\x03\x00\xFF\xD8img" {
			t.Errorf("APIC : %q", frames["APIC"])
		}
	}
	if err := AppendID3(tinyWAV(t, 10), Meta{}, nil); err != nil {
		t.Fatal("sans métadonnées : rien à faire")
	}
	notWav := filepath.Join(t.TempDir(), "x.wav")
	os.WriteFile(notWav, []byte("pas un wav, pas du tout"), 0o600)
	if err := AppendID3(notWav, Meta{Title: "x"}, nil); err == nil {
		t.Fatal("fichier non WAV refusé")
	}
}

// Pochette inutilisable : le WAV est produit quand même, sans pochette.
func TestConvertWithoutUsableCover(t *testing.T) {
	x := fake(t, "cover-fail")
	dir := t.TempDir()
	src := filepath.Join(dir, "01.src.webm")
	os.WriteFile(src, []byte("audio"), 0o600)
	cover := filepath.Join(dir, "01.cover.png")
	os.WriteFile(cover, []byte("png"), 0o600)
	dst := filepath.Join(dir, "01.wav")
	if err := x.Convert(context.Background(), src, dst, formats[0], Meta{Title: "t", Cover: cover}, 1, nil); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dst)
	if !bytes.Contains(b, []byte("TIT2")) || bytes.Contains(b, []byte("APIC")) {
		t.Fatal("étiquette sans pochette")
	}
	if _, err := os.Stat(cover); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pochette d'origine supprimée")
	}
}
