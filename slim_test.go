package main

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func blend(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(255 * x / w), uint8(255 * y / h), 90, 255})
		}
	}
	return img
}

// Versions 1 to 4 filled the computer with big previews.
func TestSlim(t *testing.T) {
	s := testStore(t)
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("cd", 16)
	small := l.thumbPath(hash)
	big := strings.Replace(small, ".t.jpg", ".p.jpg", 1)
	writeJPEG(small, blend(480, 360), 80)
	writeJPEG(big, blend(1600, 1200), 82)
	keep := filepath.Join(l.dir, "previews", "notes.txt")
	os.WriteFile(keep, nil, 0o644)

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	l.slim(stopped)
	if _, err := os.Stat(big); err != nil || s.Setting("slim", "") != "" {
		t.Fatal("closing part way must not count as done")
	}
	l.slim(context.Background())
	if _, err := os.Stat(big); err == nil {
		t.Error("the big one is still there")
	}
	f, err := os.Open(small)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := jpeg.DecodeConfig(f)
	if err != nil || c.Width != 320 || c.Height != 240 {
		t.Errorf("%dx%d %v", c.Width, c.Height, err)
	}
	if _, err := os.Stat(keep); err != nil || s.Setting("slim", "") != "1" {
		t.Error(err, s.Setting("slim", ""))
	}
}

// The quick way of shrinking must look the same as the careful one.
func TestRoughly(t *testing.T) {
	for _, size := range [][2]int{{4000, 3000}, {3001, 4007}, {9000, 700}} {
		p := filepath.Join(t.TempDir(), "a.jpg")
		if err := writeJPEG(p, blend(size[0], size[1]), 95); err != nil {
			t.Fatal(err)
		}
		f, _ := os.Open(p)
		img, err := jpeg.Decode(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		slow, quick := shrink(img, thumbSize).(*image.RGBA), shrink(roughly(img, thumbSize), thumbSize).(*image.RGBA)
		if d := slow.Bounds().Size().Sub(quick.Bounds().Size()); d.X*d.X > 1 || d.Y*d.Y > 1 {
			t.Fatal(size, slow.Bounds(), quick.Bounds())
		}
		b := slow.Bounds().Intersect(quick.Bounds())
		for y := 0; y < b.Dy(); y += 5 {
			for x := 0; x < b.Dx(); x += 5 {
				p, q := slow.RGBAAt(x, y), quick.RGBAAt(x, y)
				for _, d := range []int{int(p.R) - int(q.R), int(p.G) - int(q.G), int(p.B) - int(q.B)} {
					if d > 8 || d < -8 {
						t.Fatalf("%v at %d,%d: %v and %v", size, x, y, p, q)
					}
				}
			}
		}
	}
}

func TestShelvesSticksAndFolders(t *testing.T) {
	s := testStore(t)
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: s, lib: l}
	red, _ := s.EnsureSource("stick", "red", "")
	s.NumberStick(red.ID)
	add := func(source int64, hash, path string, year int, kind string) {
		t.Helper()
		if err := s.AddCopy(source, Found{Hash: hash, Kind: kind, OK: true, Date: day(year, 5, 5), Path: path, SearchPath: path}); err != nil {
			t.Fatal(err)
		}
	}
	add(l.pcID, "a", "C:/Pics/Dogs/a.jpg", 2001, "photo")
	add(red.ID, "a", "Dogs/a.jpg", 2001, "photo")
	add(red.ID, "a", "Dogs/again.jpg", 2001, "photo")
	for i := range 5 {
		add(red.ID, fmt.Sprint("b", i), fmt.Sprintf("Dogs/Old/b%d.jpg", i), 1999, "photo")
	}
	add(red.ID, "v", "v.mp4", 2003, "video")
	s.SetFav(6, true) // b4
	s.version.Add(1)

	years, err := s.YearShelf()
	if err != nil || len(years) != 3 || years[0].Year != 2003 || years[2].Count != 5 || len(years[2].Covers) != 3 || years[2].Covers[0] != "b4" || fmt.Sprint(years[0].Covers) != "[v]" {
		t.Fatalf("%+v %v", years, err)
	}
	stats, err := s.StickStats(l.pcID)
	if st := stats[red.ID]; err != nil || st.Photos != 6 || st.Videos != 1 || st.NotOnPC != 6 || st.From != 1999 || st.To != 2003 || len(st.Covers) != 4 || st.Covers[0] != "b4" {
		t.Fatalf("%+v %v", st, err)
	}
	tree, err := a.folderTree()
	if err != nil {
		t.Fatal(err)
	}
	if f := tree.folders[folderKey(red.ID, "Dogs")]; f == nil || f.Count != 7 || f.Subs != 1 || f.Covers[0] != "b4" || len(f.Covers) != 3 {
		t.Fatalf("%+v", f)
	}
	im := NewImmich(s, l)
	im.cfg = immichConfig{URL: "http://127.0.0.1:1", Key: "k", Send: true}
	s.db.Exec("UPDATE photos SET send_tries=3 WHERE hash='v'")
	if st := im.Status(); st.Ready != 1 || st.Waiting != 5 || st.Stuck != 1 || len(st.WaitingOn) != 1 || st.WaitingOn[0] != "Stick 1" {
		t.Fatalf("%+v", st)
	}
}
