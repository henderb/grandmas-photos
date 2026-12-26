package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

	// Plurals, both ways, and choices.
	add(blue, "robin", "bird feeder/robin.jpg", "", day(2011, 3, 3), "photo")
	add(blue, "owls", "birds/owls.jpg", "", day(2012, 3, 3), "photo")
	add(blue, "pup", "puppies/a.jpg", "", day(2012, 4, 4), "photo")
	add(blue, "church", "Old church/a.jpg", "", day(2013, 3, 3), "photo")
	add(blue, "jack", "Jack/a.jpg", "", day(2009, 8, 8), "photo")
	add(blue, "jack2", "Jack/b.jpg", "", day(2014, 8, 8), "photo")
	add(blue, "falls", "Water Falls/a.jpg", "", day(2010, 8, 8), "photo")
	add(blue, "bus", "bus/a.jpg", "", day(2010, 1, 8), "photo")
	s.version.Add(1) // as at the end of reading a stick
	ids, _ = s.ints("SELECT id FROM photos")
	for _, id := range ids {
		p, _ := s.Photo(id)
		names[id] = p.Hash
	}
	for q, want := range map[string]string{
		"birds":                    "[owls robin]",
		"bird":                     "[owls robin]",
		"puppy":                    "[pup]",
		"puppies":                  "[pup]",
		"old churches":             "[church]",
		"buses":                    "[bus]",
		"emma or jack":             "[jack2 jack emma]",
		"emma OR jack 2009":        "[jack emma]",
		"2009 emma or jack":        "[jack emma]",
		"emma or jack or birds":    "[jack2 owls robin jack emma]",
		"emma, jack or birds":      "[jack2 owls robin jack emma]",
		"emma, jack, or birds":     "[jack2 owls robin jack emma]",
		"jack 2009 or 2014":        "[jack2 jack]",
		"2009 or 2014 jack":        "[jack2 jack]",
		"jack 2014 or emma 2009":   "[jack2 emma]",
		"june or july 2015":        "[clip]",
		"water falls or puppies":   "[pup falls]",
		"videos or 2014":           "[clip jack2]",
		"christmas or 2014":        "[tree xmas15 jack2]",
		"jack in 2009 or 2014":     "[jack2 jack]",
		"birds or jack in 2011":    "[robin]",
		"emma or":                  "[emma]",
		"or":                       "[tree xmas15 clip jack2 church pup owls robin falls bus jack emma]",
		"Portland, OR":             "[xmas15]",
		"Portland, OR 2015":        "[xmas15]",
		"photos or videos of jack": "[jack2 jack]",
		"emmma or jackk 2009":      "[jack emma]",
		"stick 2 or stick 1 2016":  "[tree]",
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
			t.Errorf("%q: got %v, want %s (understood %q)", q, list, want, parsed.Labels)
		}
	}
	both := s.Parse("dogs or cats at the beach 2015", nil)
	if fmt.Sprint(both.Visual) != "[dogs or cats beach]" || fmt.Sprint(both.Labels) != "[“dogs” or “cats” “beach” 2015]" {
		t.Errorf("%q %q", both.Visual, both.Labels)
	}
	apart := s.Parse("birds in portland or fish in seattle", nil)
	if fmt.Sprint(apart.Labels) != "[“birds” + “portland” or “fish” + “seattle”]" {
		t.Errorf("%q", apart.Labels)
	}
	s.db.Exec("DELETE FROM copies WHERE photo_id>4")
	s.db.Exec("DELETE FROM photos WHERE id>4")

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
		{none, none, "1998 to 2015 Pictures/a.jpg", "2020-03-04T05:06:07", 0},
		{none, none, "1998 to 2015 Pictures/2004/a.jpg", "2004-07-01T00:00:00", 0},
		{none, file, "2020 trip/a.jpg", "2020-03-04T05:06:07", 304},
		{none, none, "misc/DSC02009.jpg", "2020-03-04T05:06:07", 0},
	} {
		d := bestDate(c.original, c.edited, c.path, file)
		if d.Taken() != c.want || d.MD() != c.md {
			t.Errorf("%s: %s md %d", c.path, d.Taken(), d.MD())
		}
	}
}

func TestGuessDate(t *testing.T) {
	for path, want := range map[string]guess{
		"Christmas 1998.jpg":                    {1998, 1998, 12, 25, true},
		"Christmas1998 (3).jpg":                 {1998, 1998, 12, 25, true},
		"misc/Dad fishing 1965 003.jpg":         {1965, 1965, 0, 0, false},
		"misc/1987-003.jpg":                     {1987, 1987, 0, 0, false},
		"12-25-98 tree.jpg":                     {1998, 1998, 12, 25, false},
		"7.4.03/a.jpg":                          {2003, 2003, 7, 4, false},
		"07-04-2003.jpg":                        {2003, 2003, 7, 4, false},
		"July 4, 1976 parade.jpg":               {1976, 1976, 7, 4, false},
		"25 Dec 1998.jpg":                       {1998, 1998, 12, 25, false},
		"June 1987/scan3.jpg":                   {1987, 1987, 6, 0, false},
		"June 87/scan3.jpg":                     {1987, 1987, 6, 0, false},
		"1987 June/scan3.jpg":                   {1987, 1987, 6, 0, false},
		"1987-06/scan3.jpg":                     {1987, 1987, 6, 0, false},
		"6-1987/scan3.jpg":                      {1987, 1987, 6, 0, false},
		"2019/07/IMG_2001.jpg":                  {2019, 2019, 7, 0, false},
		"2019/07 July/x.jpg":                    {2019, 2019, 7, 0, false},
		"1998/Christmas/x.jpg":                  {1998, 1998, 12, 25, true},
		"Reunion '87/x.jpg":                     {1987, 1987, 0, 0, false},
		"Reunion ’05/x.jpg":                     {2005, 2005, 0, 0, false},
		"1980s/x.jpg":                           {1980, 1989, 0, 0, false},
		"the 70's/x.jpg":                        {1970, 1979, 0, 0, false},
		"1980s/Hawaii 1983.jpg":                 {1983, 1983, 0, 0, false},
		"1998-99 school/x.jpg":                  {1998, 1999, 0, 0, false},
		"2001 to 2020 Photos/x.jpg":             {},
		"2024 Photos/x.jpg":                     {2024, 2024, 0, 0, false},
		"2001 to 2020 Photos/2004/x.jpg":        {2004, 2004, 0, 0, false},
		"2001 to 2020 Photos/Mom 1961.jpg":      {1961, 1961, 0, 0, false},
		"C:/Users/jane1945/Pictures/1972/a.jpg": {1972, 1972, 0, 0, false},
		// Not dates.
		"C:/Users/jane1945/Pictures/a.jpg": {},
		"IMG_1987.jpg":                     {},
		"DSC1998.jpg":                      {},
		"100_1954.jpg":                     {},
		"P1010023.jpg":                     {},
		"Scan 1965.jpg":                    {},
		"Picture 2004.jpg":                 {},
		"sunset 1920x1080.jpg":             {},
		"Recipes 1997 items/x.jpg":         {},
		"1957 Chevy.jpg":                   {},
		"1912 Oak Street.jpg":              {},
		"House built in 1912.jpg":          {},
		"Aunt June.jpg":                    {},
		"June 12.jpg":                      {},
		"Grandpa in his 80s/x.jpg":         {},
		"3-D pics/a 1_2_03.jpg":            {},
		"Zoo 186 folders/lion.jpg":         {},
		"02-30-1999x/a.jpg":                {1999, 1999, 0, 0, false},
	} {
		if got := guessDate(path); got != want {
			t.Errorf("%s: %+v, want %+v", path, got, want)
		}
	}
}

// Photos catalogued before we could read names get better dates on their own.
func TestRedate(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	src, _ := s.EnsureSource("stick", "k", "")
	copied := time.Date(2026, 3, 4, 5, 6, 7, 0, time.Local)
	scan := time.Date(2014, 5, 6, 7, 8, 9, 0, time.Local)
	add := func(path string, d Date, scanned time.Time) {
		t.Helper()
		if err := s.AddCopy(src.ID, Found{Hash: path, Kind: "photo", Date: d, Scanned: scanned, Path: path, Mtime: copied.Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	add("Christmas 1998.jpg", Date{Time: copied, Rank: rankFile}, time.Time{})
	add("Reunion 1987/a.jpg", Date{Time: copied, Rank: rankEdited}, time.Time{})
	add("1965 album/scan.jpg", Date{Time: scan, Rank: rankCamera}, time.Time{})
	add("1912 house/real.jpg", Date{Time: scan, Rank: rankCamera}, time.Time{})
	add("Birds/robin.jpg", Date{Time: copied, Rank: rankFile}, time.Time{})
	add("Summer 1999/corrected.jpg", Date{Time: scan, Rank: rankPerson}, time.Time{})
	s.SetSetting("dates", "")
	s.Close()
	if s, err = OpenStore(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check := func(id int64, want string, rank int) {
		t.Helper()
		if p, err := s.Photo(id); err != nil || whenText(p) != want || p.DateRank != rank || p.Year != p.Date().OnShelf() {
			t.Errorf("photo %d: %s (rank %d, year %d), want %s; %v", id, whenText(p), p.DateRank, p.Year, want, err)
		}
	}
	check(1, "Probably December 1998", rankFolder)
	check(2, "Around 1987", rankFolder)
	check(3, "Tuesday, May 6, 2014", rankCamera) // until we can read it again
	check(5, "Not sure when", rankFile)
	check(6, "Tuesday, May 6, 2014", rankPerson)
	for _, c := range func() []Copy { c, _ := s.copyRows("1=1"); return c }() {
		if again := c.PhotoID == 3 || c.PhotoID == 4; again != (c.Mtime == 0) {
			t.Errorf("%s: mtime %d", c.Path, c.Mtime)
		}
	}
	// The stick comes back: one was made by a scanner, the other by a camera.
	add("1965 album/scan.jpg", bestDate(time.Time{}, scan, "1965 album/scan.jpg", copied), scan)
	add("1912 house/real.jpg", bestDate(scan, scan, "1912 house/real.jpg", copied), time.Time{})
	check(3, "Around 1965", rankFolder)
	check(4, "Tuesday, May 6, 2014", rankCamera)
}

func TestScanners(t *testing.T) {
	for maker, want := range map[string]bool{
		"EPSON Perfection V600": true, "Canon CanoScan LiDE 220": true, "HP OfficeJet 4650": true, "Canon MG3600 series": true,
		"Canon Canon PowerShot SX620 HS": false, "Apple iPhone 12 17.1": false, "samsung SM-G991U": false, "SEIKO EPSON CORP. PhotoPC 850Z": false,
		"NIKON CORPORATION NIKON D3400": false, "  ": false, "Canon Canon EOS M50": false, "Hewlett-Packard HP PhotoSmart C945": false,
	} {
		if isScanner(maker) != want {
			t.Error(maker)
		}
	}
}

// A redrawn preview has to show up, even if the window has seen the old one.
func TestRedrawnPreviewIsShown(t *testing.T) {
	s := testStore(t)
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: s, lib: l}
	hash := strings.Repeat("ab", 16)
	os.MkdirAll(filepath.Dir(l.thumbPath(hash)), 0o755)
	get := func(since string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/thumb/"+hash, nil)
		r.SetPathValue("hash", hash)
		r.Header.Set("If-Modified-Since", since)
		w := httptest.NewRecorder()
		a.picture(w, r)
		return w
	}
	os.WriteFile(l.thumbPath(hash), []byte("old"), 0o644)
	os.Chtimes(l.thumbPath(hash), time.Now(), time.Now().Add(-time.Hour))
	first := get("")
	seen := first.Header().Get("Last-Modified")
	if again := get(seen); again.Code != 304 || first.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatal(again.Code, first.Header())
	}
	os.WriteFile(l.thumbPath(hash), []byte("new"), 0o644)
	if w := get(seen); w.Code != 200 || w.Body.String() != "new" {
		t.Fatal(w.Code, w.Body)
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
