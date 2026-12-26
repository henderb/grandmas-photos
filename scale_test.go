package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Run with SCALE=40000 to see how it feels with a lifetime of photos.
func TestScale(t *testing.T) {
	n := 0
	fmt.Sscan(os.Getenv("SCALE"), &n)
	if n == 0 {
		t.Skip("set SCALE to run")
	}
	s := testStore(t)
	// Only here: waiting for the disk after every photo would take the whole time.
	if _, err := s.db.Exec("PRAGMA synchronous=NORMAL"); err != nil {
		t.Fatal(err)
	}
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: s, lib: l, immich: NewImmich(s, l), lists: map[string]listing{}}
	timed := func(what string, limit time.Duration, fn func()) {
		start := time.Now()
		fn()
		took := time.Since(start)
		t.Logf("%-28s %v", what, took.Round(time.Millisecond))
		if took > limit {
			t.Errorf("%s is too slow", what)
		}
	}
	// 120,000 of every 300,000 on the computer, the rest spread over 24 sticks.
	places := []int64{l.pcID}
	for i := range 24 {
		src, _ := s.EnsureSource("stick", fmt.Sprint("stick", i), "")
		s.NumberStick(src.ID)
		places = append(places, src.ID)
	}
	timed(fmt.Sprint("adding ", n), time.Hour, func() {
		for i := range n {
			at, p := places[0], fmt.Sprintf("C:/Users/G/Desktop/Animals/Kind %d/Trip %d %d/IMG_%d.jpg", i%186, i%900, 1960+i%900%60, i)
			if i%5 > 1 {
				at, p = places[1+i%24], fmt.Sprintf("Animals/Kind %d/Trip %d %d/IMG_%d.jpg", i%186, i%900, 1960+i%900%60, i)
			}
			if err := s.AddCopy(at, Found{Hash: fmt.Sprintf("%032x", i), Kind: "photo", OK: true, Look: int64(i/3) * 7919 * 104729, Date: Date{Time: day(2000+i%26, 1+i%12, 1+i%28).Time, Rank: i % 5}, Path: p, SearchPath: searchPath(p)}); err != nil {
				t.Fatal(err)
			}
		}
	})
	for _, f := range []string{"photos.db", "photos.db-wal"} {
		if info, err := os.Stat(filepath.Join(s.dir, f)); err == nil {
			t.Logf("%s: %d MB", f, info.Size()>>20)
		}
	}
	timed("guessing dates again", time.Minute, func() {
		s.SetSetting("dates", "")
		if err := s.redate(); err != nil {
			t.Fatal(err)
		}
	})
	timed("front page", time.Second, func() { s.YearShelf() })
	timed("first search", 2*time.Second, func() { a.results("trip 7", 0, true) })
	timed("search with a typo", time.Second, func() { a.results("anmials 2012", 0, true) })
	timed("everything", time.Second, func() { a.results("all photos", 0, true) })
	timed("next page", 300*time.Millisecond, func() { a.results("all photos", 80, false) })
	timed("folders", 2*time.Second, func() { a.folderTree() })
	timed("not sure when", 2*time.Second, func() { a.unsureFolders() })
	timed("one folder", 300*time.Millisecond, func() {
		a.results(fmt.Sprintf("folder:%d:C:/Users/G/Desktop/Animals/Kind 3/Trip 3 1963", l.pcID), 0, true)
	})
	timed("my sticks", 2*time.Second, func() { a.stickCards() })
	timed("on this day", 200*time.Millisecond, func() {
		s.db.QueryRow("SELECT COUNT(*) FROM photos WHERE copies>0 AND md=1225 AND date_rank>=3 AND year<2026").Scan(new(int))
	})
	a.immich.cfg = immichConfig{URL: "http://127.0.0.1:1", Key: "k", Send: true}
	timed("immich status", time.Second, func() { a.immich.Status() })
	timed("next to send", 2*time.Second, func() { a.immich.sendNext(t.Context(), a.immich.cfg) })
	timed("another to send", 50*time.Millisecond, func() { a.immich.sendNext(t.Context(), a.immich.cfg) })
	timed("one more photo", 50*time.Millisecond, func() {
		s.AddCopy(l.pcID, Found{Hash: "one more", Kind: "photo", OK: true, Date: day(2001, 1, 1), Path: "C:/x.jpg"})
	})
	timed("front page while reading", 50*time.Millisecond, func() { s.YearShelf() })
	timed("search while reading", time.Second, func() { a.results("trip 8", 0, true) })
	timed("folders while reading", 50*time.Millisecond, func() { a.folderTree() })
}
