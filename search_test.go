package main

import (
	"fmt"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func day(y, m, d int) Date {
	return Date{Time: time.Date(y, time.Month(m), d, 12, 0, 0, 0, time.Local), Rank: rankCamera}
}

func TestSearch(t *testing.T) {
	s := testStore(t)
	red, _ := s.EnsureSource("stick", "k1", "KINGSTON")
	blue, _ := s.EnsureSource("stick", "k2", "")
	s.NumberStick(red.ID)
	s.NumberStick(blue.ID)
	s.NumberStick(red.ID) // keeps the number it has
	if red, _ = s.Source(red.ID); red.Number != 1 {
		t.Fatal("red is", red.Number)
	}
	if blue, _ = s.Source(blue.ID); blue.Number != 2 {
		t.Fatal("blue is", blue.Number)
	}
	if err := s.NameSource(red.ID, "Church trips", "red", "Kitchen drawer"); err != nil {
		t.Fatal(err)
	}
	add := func(src Source, name, path, place string, d Date, kind string) {
		t.Helper()
		if err := s.AddCopy(src.ID, Found{Hash: name, Kind: kind, Date: d, OK: true, Place: place, Path: path, SearchPath: searchPath(path), Size: 9, Mtime: 9}); err != nil {
			t.Fatal(err)
		}
	}
	add(red, "xmas15", "DCIM/IMG_2009.jpg", "Portland, Oregon, United States", day(2015, 12, 25), "photo")
	add(red, "tree", "Christmas/tree.jpg", "", day(2016, 7, 4), "photo")
	add(blue, "emma", "EmmaBirthday/a1.jpg", "Lisbon, Portugal", day(2009, 6, 12), "photo")
	add(blue, "clip", "clips/dance.mp4", "", day(2015, 6, 1), "video")
	add(red, "emma", "backup/emma.jpg", "", day(2009, 6, 12), "photo") // same photo, second stick

	var names = map[int64]string{}
	ids, _ := s.ints("SELECT id FROM photos")
	for _, id := range ids {
		p, _ := s.Photo(id)
		names[id] = p.Hash
	}
	if len(names) != 4 {
		t.Fatalf("duplicate photo was not merged: %v", names)
	}
	for q, want := range map[string]string{
		"":                         "[tree xmas15 clip emma]",
		"christmas":                "[tree xmas15]",
		"Chrismas":                 "[tree xmas15]",
		"photos of christmas 2015": "[xmas15]",
		"2009":                     "[emma]",
		"emma's birthday":          "[emma]",
		"emmma":                    "[emma]",
		"portugal":                 "[emma]",
		"port":                     "[xmas15 emma]",
		"june":                     "[clip emma]",
		"12 june":                  "[emma]",
		"12th of june 2009":        "[emma]",
		"june 12":                  "[emma]",
		"june 2015":                "[clip]",
		"stick 2":                  "[clip emma]",
		"church":                   "[tree xmas15 emma]",
		"red":                      "[tree xmas15 emma]",
		"videos":                   "[clip]",
		"2010s":                    "[tree xmas15 clip]",
		"2009 to 2015":             "[xmas15 clip emma]",
		"4th of july":              "[tree]",
		"zebra":                    "[]",
	} {
		sources, _ := s.Sources()
		parsed := s.Parse(q, sources)
		got, err := s.Search(parsed)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		var list []string
		for _, id := range got {
			list = append(list, names[id])
		}
		if fmt.Sprint(list) != want {
			t.Errorf("%q: got %v, want %s (understood %v)", q, list, want, parsed.Labels)
		}
	}

	// Forgetting a stick hides only what was nowhere else.
	if err := s.ForgetSource(red.ID); err != nil {
		t.Fatal(err)
	}
	sources, _ := s.Sources()
	got, _ := s.Search(s.Parse("", sources))
	if len(got) != 2 {
		t.Errorf("after forgetting: %d photos", len(got))
	}
	next, _ := s.EnsureSource("stick", "k3", "")
	s.NumberStick(next.ID)
	next, _ = s.Source(next.ID)
	if next.Number != 3 {
		t.Errorf("stick number %d was reused", next.Number)
	}
}

func TestNotesAndPeopleAreSearchable(t *testing.T) {
	s := testStore(t)
	src, _ := s.EnsureSource("stick", "k", "")
	s.AddCopy(src.ID, Found{Hash: "h", Kind: "photo", Date: day(2001, 1, 2), Path: "x/picnic.jpg", SearchPath: "x picnic"})
	if err := s.SetNote(1, "Aunt Rosé"); err != nil {
		t.Fatal(err)
	}
	s.reword(1, func(p *Photo) { p.People = "Jack Smith" })
	s.db.Exec("UPDATE photos SET immich_id='asset'")
	for _, q := range []string{"rose", "picnic", "jack", "aunt picnic smith"} {
		if ids, err := s.Search(s.Parse(q, nil)); err != nil || len(ids) != 1 {
			t.Errorf("%q: %v %v", q, ids, err)
		}
	}
	// A person is a fact; "beach" is left for the picture search.
	q := s.Parse("jack at the beach", nil)
	if fmt.Sprint(q.Visual) != "[beach]" {
		t.Errorf("visual words: %v", q.Visual)
	}
	if ids, err := s.SearchImmich(q, []string{"other", "asset"}); err != nil || len(ids) != 1 {
		t.Errorf("immich match: %v %v", ids, err)
	}
	if ids, _ := s.SearchImmich(s.Parse("jack beach 1999", nil), []string{"asset"}); len(ids) != 0 {
		t.Errorf("the year was ignored")
	}
}

func TestBestDate(t *testing.T) {
	file := time.Date(2020, 3, 4, 5, 6, 7, 0, time.Local)
	none := time.Time{}
	for _, c := range []struct {
		original, edited time.Time
		path, want       string
		md               int
	}{
		{time.Date(2011, 5, 6, 7, 8, 9, 0, time.Local), none, "2005/a.jpg", "2011-05-06T07:08:09", 506},
		{none, none, "WhatsApp/IMG-20190704-WA0001.jpg", "2019-07-04T00:00:00", 704},
		{none, none, "x/20180102_030405.jpg", "2018-01-02T00:00:00", 102},
		{none, none, "Old albums 1990-2005/1997 Hawaii/scan3.jpg", "1997-07-01T00:00:00", 0},
		{none, none, "1998 to 2015 Pictures/a.jpg", "2020-03-04T05:06:07", 304},
		{none, none, "1998 to 2015 Pictures/2004/a.jpg", "2004-07-01T00:00:00", 0},
		{none, file, "2020 trip/a.jpg", "2020-03-04T05:06:07", 304},
		{none, none, "misc/DSC02009.jpg", "2020-03-04T05:06:07", 304},
	} {
		d := bestDate(c.original, c.edited, c.path, file)
		if d.Taken() != c.want || d.MD() != c.md {
			t.Errorf("%s: %s md %d", c.path, d.Taken(), d.MD())
		}
	}
}

func TestPlaces(t *testing.T) {
	for want, at := range map[string][2]float64{
		"Portland, Oregon, United States": {45.52, -122.67},
		"":                                {0, -140},
	} {
		if got := placeName(at[0], at[1]); got != want {
			t.Errorf("%v: %q", at, got)
		}
	}
}

func TestDamagedCatalogueIsRestored(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	src, _ := s.EnsureSource("stick", "k", "")
	s.NameSource(src.ID, "Hawaii", "blue", "")
	if err := s.backup(); err != nil { // today's already exists, so make it afresh
		t.Fatal(err)
	}
	s.Close()
	s, err = func() (*Store, error) { removeBackups(dir); return OpenStore(dir) }()
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	junk(t, dir)
	s, err = OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, _ := s.Sources()
	if len(all) != 1 || all[0].Name != "Hawaii" {
		t.Fatalf("lost the stick names: %+v", all)
	}
}

func TestLeavingFoldersOut(t *testing.T) {
	s := testStore(t)
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetSetting("left_out", "C:/Users/G/Desktop/Backgrounds\nstick:7:Old")
	o := l.leaveOut()
	for p, want := range map[string]bool{
		"C:/Users/G/Desktop/Taxes 2021":      true,
		"C:/Users/G/Desktop/old taxes, misc": true,
		"C:/Users/G/Desktop/RENTALS":         true,
		"C:/Users/G/Desktop/Family":          false,
		"C:/Users/G/Desktop/Taxidermy":       false,
		"C:/users/g/desktop/backgrounds":     true,
		"C:/Users/G/Pictures/Backgrounds":    false,
		"stick:7:Old":                        true,
		"stick:8:Old":                        false,
		"stick:8:Taxes":                      true,
	} {
		if o.skips(p) != want {
			t.Errorf("%s: skipped %v", p, !want)
		}
	}
	add := func(p string) {
		s.AddCopy(l.pcID, Found{Hash: p, Kind: "photo", Date: day(2020, 1, 1), Path: p, SearchPath: searchPath(p)})
	}
	add("C:/Users/G/Desktop/Backgrounds/a/1.jpg")
	add("C:/Users/G/Desktop/Birds_100%/2.jpg")
	add("C:/Users/G/Desktop/Birds_100%/Owls/3.jpg")
	if err := l.forgetLeftOut(); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.Search(s.Parse("", nil)); len(ids) != 2 {
		t.Errorf("%d photos left, want 2", len(ids))
	}
	q, ok := inFolder(fmt.Sprintf("folder:%d:C:/Users/G/Desktop/Birds_100%%", l.pcID))
	if ids, err := s.Search(q); !ok || err != nil || len(ids) != 1 {
		t.Errorf("directly in the folder: %v %v", ids, err)
	}
}
