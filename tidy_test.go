package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTidyAndPutBack(t *testing.T) {
	home := t.TempDir()
	t.Setenv("FAKE_HOME", home)
	desk, pics := filepath.Join(home, "Desktop"), filepath.Join(home, "Pictures")
	write := func(p string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(p), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bird, owl := filepath.Join(desk, "Birds", "a.jpg"), filepath.Join(desk, "Owls", "b.jpg")
	write(bird)
	write(owl)
	write(filepath.Join(pics, tidyName, "Owls", "already here.jpg"))
	s := testStore(t)
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.AddCopy(l.pcID, Found{Hash: "h", Kind: "photo", Date: day(2020, 1, 1), Path: filepath.ToSlash(bird)})
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	moved, stuck, err := l.Tidy([]string{"Birds", "Owls", "../Pictures", ""})
	if err != nil || moved != 1 || len(stuck) != 1 || stuck[0] != "Owls" {
		t.Fatal(moved, stuck, err)
	}
	now := filepath.Join(pics, tidyName, "Birds", "a.jpg")
	if !exists(now) || exists(bird) || !exists(owl) {
		t.Fatal("files are in the wrong place")
	}
	if c, _ := s.CopiesOf(1); len(c) != 1 || c[0].Path != filepath.ToSlash(now) {
		t.Fatal("the catalogue lost track", c)
	}
	if moved, stuck, err = l.PutBack(); err != nil || moved != 1 || len(stuck) != 0 || !exists(bird) {
		t.Fatal(moved, stuck, err)
	}
	if c, _ := s.CopiesOf(1); c[0].Path != filepath.ToSlash(bird) {
		t.Fatal("the catalogue lost track going back", c)
	}
	if len(l.moves()) != 0 {
		t.Fatal("still thinks something is moved")
	}
}
