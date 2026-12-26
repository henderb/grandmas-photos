package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestStacks(t *testing.T) {
	s := testStore(t)
	src, _ := s.EnsureSource("stick", "k", "")
	noon := time.Date(2015, 6, 1, 12, 0, 0, 0, time.Local)
	const a, b = int64(0x0ff0_a5a5_3c3c_9696), int64(0x5a5a_0ff0_9696_c3c3)
	add := func(name string, at time.Time, look int64, rank int, kind string) {
		t.Helper()
		if err := s.AddCopy(src.ID, Found{Hash: name, Kind: kind, OK: true, Look: look, Date: Date{Time: at, Rank: rank}, Path: name + ".jpg"}); err != nil {
			t.Fatal(err)
		}
	}
	add("one", noon, a, rankCamera, "photo")
	add("two", noon.Add(5*time.Second), a^3, rankCamera, "photo")
	add("three", noon.Add(50*time.Second), a^7, rankCamera, "photo")
	add("other", noon.Add(55*time.Second), b, rankCamera, "photo") // looks different
	add("later", noon.Add(10*time.Minute), a, rankCamera, "photo") // same view, another time
	add("clip", noon.Add(10*time.Minute), a, rankCamera, "video")  // never a video
	add("undated", noon.Add(10*time.Minute), a, rankFile, "photo") // nor without a real time
	add("sky1", noon.Add(time.Hour), 1, rankCamera, "photo")       // too plain to tell
	add("sky2", noon.Add(time.Hour+time.Second), 1, rankCamera, "photo")

	show := func(l listing) string {
		var out []string
		for _, id := range l.ids {
			p, _ := s.Photo(id)
			n := p.Hash
			for _, m := range l.stacks[id] {
				q, _ := s.Photo(m)
				n += "/" + q.Hash
			}
			out = append(out, n)
		}
		return strings.Join(out, " ")
	}
	everything := s.Parse("", nil)
	l, err := s.find(everything, true)
	if want := "sky2 sky1 clip later other three/one/two/three undated"; err != nil || show(l) != want || l.total != 9 {
		t.Errorf("got %s (%d), want %s; %v", show(l), l.total, want, err)
	}
	if l.lead(1) != 3 || l.lead(4) != 4 {
		t.Error("lead", l.lead(1), l.lead(4))
	}
	s.SetFav(2, true)
	if l, _ = s.find(everything, true); !strings.Contains(show(l), " two/one/two/three ") {
		t.Error("a favorite should stand for its stack:", show(l))
	}
	if ids, _ := s.Search(everything); len(ids) != 9 {
		t.Error("without stacks:", len(ids))
	}
}

func TestLookOf(t *testing.T) {
	photo := func(shift, light int) image.Image {
		img := image.NewRGBA(image.Rect(0, 0, 320, 240))
		for y := range 240 {
			for x := range 320 {
				v := uint8(40 + light)
				if (x+shift)/53%2 == (y/47)%2 {
					v = uint8(180 + light)
				}
				img.Set(x, y, color.RGBA{v, v, v, 255})
			}
		}
		return img
	}
	if d := alike(lookOf(photo(0, 0)), lookOf(photo(4, 20))); d > stackNear {
		t.Error("nearly the same, but", d)
	}
	if d := alike(lookOf(photo(0, 0)), lookOf(photo(53, 0))); d <= stackNear {
		t.Error("the opposite, but", d)
	}
	if blank := lookOf(image.NewRGBA(image.Rect(0, 0, 320, 240))); blank == 0 || !plain(blank) {
		t.Error("blank", blank)
	}
}

func TestMovieDate(t *testing.T) {
	box := func(name string, body []byte) []byte {
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), name...), body...)
	}
	filmed := time.Date(2012, 7, 4, 15, 0, 0, 0, time.UTC)
	header := func(at int64) []byte {
		return append(binary.BigEndian.AppendUint32(make([]byte, 4), uint32(at)), make([]byte, 90)...)
	}
	file := func(at int64) []byte {
		return bytes.Join([][]byte{box("ftyp", []byte("isom")), box("mdat", make([]byte, 5000)), box("moov", append(box("free", nil), box("mvhd", header(at))...))}, nil)
	}
	good := file(filmed.Unix() + 2082844800)
	if got := movieDate(bytes.NewReader(good), int64(len(good))); !got.Equal(filmed) {
		t.Error(got)
	}
	never := file(0)
	if got := movieDate(bytes.NewReader(never), int64(len(never))); !got.IsZero() {
		t.Error("clock never set:", got)
	}
	for cut := 0; cut < len(good); cut += 7 { // damaged files must not trip it
		movieDate(bytes.NewReader(good[:cut]), int64(len(good)))
	}
	movieDate(bytes.NewReader(bytes.Repeat([]byte{0xff}, 4000)), 4000)
}

func TestNotSureWhen(t *testing.T) {
	s := testStore(t)
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := NewApp(context.Background(), s, l, NewImmich(s, l))
	src, _ := s.EnsureSource("stick", "k", "")
	s.NumberStick(src.ID)
	add := func(path string, d Date) {
		t.Helper()
		if err := s.AddCopy(src.ID, Found{Hash: fmt.Sprintf("%032x", len(path)*1000+int(path[len(path)-5])), Kind: "photo", OK: true, Date: d, Path: path, SearchPath: path}); err != nil {
			t.Fatal(err)
		}
	}
	copied := Date{Time: time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local), Rank: rankFile}
	add("Slides/box/1.jpg", copied)
	add("Slides/box/2.jpg", copied)
	add("Slides/box/dated 3.jpg", day(2003, 5, 5))
	add("Slides/box/deeper/4.jpg", copied)

	count := func(q string) int {
		ids, err := s.Search(s.Parse(q, nil))
		if err != nil {
			t.Fatal(err)
		}
		return len(ids)
	}
	if count("2026") != 0 || count("december") != 0 || count("christmas") != 0 || count("this month") != 0 || count("not sure when") != 3 || count("slides") != 4 {
		t.Error("undated photos are turning up under dates")
	}
	years, _ := s.YearShelf()
	if len(years) != 2 || years[0].Year != 2003 || years[1].Year != 0 || years[1].Count != 3 {
		t.Fatalf("%+v", years)
	}
	folders, err := a.unsureFolders()
	if err != nil || len(folders) != 2 || folders[0].Count != 2 || folders[0].Name != "box" || folders[0].Where != "in Slides on Stick 1" {
		t.Fatalf("%+v %v", folders, err)
	}

	do := func(method, path string, form url.Values) string {
		t.Helper()
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://127.0.0.1")
		r.AddCookie(&http.Cookie{Name: "photos", Value: a.token})
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	at := fmt.Sprintf("/unsure?s=%d&at=%s", src.ID, url.QueryEscape("Slides/box"))
	if b := do("GET", at, nil); !strings.Contains(b, "all 2") {
		t.Error("the folder page should offer to date both")
	}
	form := url.Values{"s": {fmt.Sprint(src.ID)}, "at": {"Slides/box"}, "year": {"1987"}, "month": {"6"}}
	if b := do("POST", "/unsure/date", form); !strings.Contains(b, "2 photos are now in June 1987") || !strings.Contains(b, "Undo that") {
		t.Error("no thanks given")
	}
	if count("1987") != 2 || count("june 1987") != 2 || count("summer 1987") != 2 || count("june 1") != 0 || count("2003") != 1 || count("not sure when") != 1 {
		t.Error("after dating:", count("1987"), count("june 1987"), count("summer 1987"), count("june 1"), count("2003"), count("not sure when"))
	}
	if p, _ := s.Photo(1); whenText(p) != "June 1987" || monthText(p) != "June 1987" {
		t.Error(whenText(p), monthText(p))
	}
	add("Slides/box/1.jpg", copied) // reading the stick again must not lose it
	if count("1987") != 2 {
		t.Error("forgotten on the next look")
	}
	if b := do("POST", "/unsure/undo", nil); !strings.Contains(b, "2 photos back here") || count("not sure when") != 3 || count("1987") != 0 {
		t.Error("undo", count("not sure when"), count("1987"))
	}
	delete(form, "month")
	do("POST", "/unsure/date", form)
	if p, _ := s.Photo(1); whenText(p) != "Around 1987" {
		t.Error(whenText(p))
	}
	form.Set("year", "3000")
	form.Set("at", "Slides/box/deeper")
	if b := do("POST", "/unsure/date", form); !strings.Contains(b, "doesn’t look right") || count("not sure when") != 1 {
		t.Error("a silly year was taken")
	}
	// One at a time, from the viewer.
	if b := do("GET", "/view/4", nil); !strings.Contains(b, "Not sure when") || !strings.Contains(b, "December 2026") {
		t.Error("viewer")
	}
	do("POST", "/view/4/date", url.Values{"year": {"1950"}})
	if count("1950") != 1 || count("not sure when") != 0 {
		t.Error("dating one photo")
	}
}
