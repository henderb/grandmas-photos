package main

import (
	"fmt"
	"os"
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
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: s, lib: l, immich: NewImmich(s, l), lists: map[string][]int64{}}
	timed := func(what string, limit time.Duration, fn func()) {
		start := time.Now()
		fn()
		took := time.Since(start)
		t.Logf("%-28s %v", what, took.Round(time.Millisecond))
		if took > limit {
			t.Errorf("%s is too slow", what)
		}
	}
	timed(fmt.Sprint("adding ", n), time.Hour, func() {
		for i := range n {
			p := fmt.Sprintf("C:/Users/G/Desktop/Animals/Kind %d/Trip %d %d/IMG_%d.jpg", i%186, i%900, 1960+i%900%60, i)
			if err := s.AddCopy(l.pcID, Found{Hash: fmt.Sprintf("%032x", i), Kind: "photo", OK: true, Date: Date{Time: day(2000+i%26, 1+i%12, 1+i%28).Time, Rank: i % 5}, Path: p, SearchPath: searchPath(p)}); err != nil {
				t.Fatal(err)
			}
		}
	})
	timed("guessing dates again", 10*time.Second, func() {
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
	timed("one folder", 300*time.Millisecond, func() {
		a.results(fmt.Sprintf("folder:%d:C:/Users/G/Desktop/Animals/Kind 3/Trip 3 1963", l.pcID), 0, true)
	})
}
