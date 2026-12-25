package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

// cameraNotes is the smallest EXIF block with a date taken.
func cameraNotes() []byte {
	var b bytes.Buffer
	put := func(v any) { binary.Write(&b, binary.BigEndian, v) }
	b.WriteString("MM\x00*")
	put(uint32(8))
	put(uint16(1)) // one entry: where the Exif block is
	put([]uint16{0x8769, 4})
	put([]uint32{1, 26, 0})
	put(uint16(1)) // one entry: DateTimeOriginal
	put([]uint16{0x9003, 2})
	put([]uint32{20, 44, 0})
	b.WriteString("2016:08:09 10:11:12\x00")
	return b.Bytes()
}

func TestIPhoneDate(t *testing.T) {
	file := append([]byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00infe\x02\x00\x00\x00\x00\x02\x00\x00Exif\x00\x00\x008iref MM\x00* not this\x00\x00\x00\x06Exif\x00\x00"), cameraNotes()...)
	var m Media
	turn := 1
	readExif(file, &m, &turn)
	if got := m.Original.Format("2006-01-02 15:04:05"); got != "2016-08-09 10:11:12" {
		t.Fatalf("date taken read as %s", got)
	}
}

func TestUpright(t *testing.T) {
	// A 2x1 picture, red then blue, as each orientation should show it.
	red, blue := color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}
	for o, want := range map[int]image.Point{1: {0, 0}, 2: {1, 0}, 3: {1, 0}, 4: {0, 0}, 5: {0, 0}, 6: {0, 0}, 7: {0, 1}, 8: {0, 1}} {
		src := image.NewRGBA(image.Rect(0, 0, 2, 1))
		src.Set(0, 0, red)
		src.Set(1, 0, blue)
		out := upright(src, o)
		if out.At(want.X, want.Y) != color.Color(red) {
			t.Errorf("orientation %d: red is not at %v", o, want)
		}
	}
}

func TestDamagedPicture(t *testing.T) {
	if _, err := decode(append([]byte("\xff\xd8\xff\xe0"), make([]byte, 9000)...), false); err == nil {
		t.Error("accepted rubbish")
	}
	if _, err := decode(append([]byte("\x00\x00\x00\x18ftypheic"), make([]byte, 9000)...), true); err == nil {
		t.Error("accepted HEIC rubbish")
	}
}
