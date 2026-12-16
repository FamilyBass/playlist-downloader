package downloader

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"unicode/utf16"
)

// AppendID3 ajoute à la fin d'un WAV un bloc RIFF « id3 » contenant une
// étiquette ID3v2.3 (titre, artiste, album, genre, année, piste, commentaire
// et pochette JPEG si cover n'est pas vide).
// Les logiciels de DJ (Rekordbox, Serato, Traktor…) lisent cette étiquette et
// ignorent souvent les champs RIFF INFO écrits par ffmpeg. La taille RIFF de
// l'en-tête est mise à jour en conséquence.
func AppendID3(path string, m Meta, cover []byte) error {
	tag := buildID3(m, cover)
	if tag == nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr [12]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return err
	}
	if string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return errors.New("pas un fichier WAV RIFF")
	}
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	var chunk bytes.Buffer
	if end%2 == 1 { // les blocs RIFF commencent sur un octet pair
		chunk.WriteByte(0)
	}
	chunk.WriteString("id3 ")
	_ = binary.Write(&chunk, binary.LittleEndian, uint32(len(tag)))
	chunk.Write(tag)
	if len(tag)%2 == 1 {
		chunk.WriteByte(0)
	}
	total := end + int64(chunk.Len())
	if total-8 > 0xFFFFFFFF {
		return errors.New("fichier trop gros pour une étiquette")
	}
	if _, err := f.Write(chunk.Bytes()); err != nil {
		return err
	}
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(total-8))
	_, err = f.WriteAt(size[:], 4)
	return err
}

// buildID3 construit une étiquette ID3v2.3 (nil si aucun champ).
func buildID3(m Meta, cover []byte) []byte {
	var frames bytes.Buffer
	for _, fr := range []struct{ id, v string }{
		{"TIT2", m.Title}, {"TPE1", m.Artist}, {"TALB", m.Album}, {"TCON", m.Genre},
		{"TYER", m.Year}, {"TRCK", m.Track},
	} {
		if v := oneLine(fr.v); v != "" {
			writeFrame(&frames, fr.id, encodeText(v))
		}
	}
	if v := oneLine(m.Comment); v != "" {
		// COMM : encodage, langue, description vide (terminée), texte.
		enc := encodeText(v)
		body := []byte{enc[0], 'f', 'r', 'a'}
		if enc[0] == 1 {
			body = append(body, 0xFF, 0xFE, 0, 0)
		} else {
			body = append(body, 0)
		}
		writeFrame(&frames, "COMM", append(body, enc[1:]...))
	}
	if len(cover) > 0 {
		// APIC : encodage, type MIME, type d'image (3 = recto), description vide, image.
		body := append([]byte("\x00image/jpeg\x00\x03\x00"), cover...)
		writeFrame(&frames, "APIC", body)
	}
	if frames.Len() == 0 {
		return nil
	}
	n := frames.Len()
	tag := []byte{'I', 'D', '3', 3, 0, 0,
		byte(n >> 21 & 0x7F), byte(n >> 14 & 0x7F), byte(n >> 7 & 0x7F), byte(n & 0x7F)} // taille « synchsafe »
	return append(tag, frames.Bytes()...)
}

func writeFrame(w *bytes.Buffer, id string, body []byte) {
	w.WriteString(id)
	_ = binary.Write(w, binary.BigEndian, uint32(len(body)))
	w.Write([]byte{0, 0})
	w.Write(body)
}

// encodeText : octet d'encodage puis texte, en ISO-8859-1 si possible,
// sinon en UTF-16 avec BOM (les deux seuls encodages d'ID3v2.3).
func encodeText(s string) []byte {
	latin1 := true
	for _, r := range s {
		if r > 0xFF {
			latin1 = false
			break
		}
	}
	if latin1 {
		out := []byte{0}
		for _, r := range s {
			out = append(out, byte(r))
		}
		return out
	}
	out := []byte{1, 0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}
