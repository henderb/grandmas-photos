package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Run with HEIC_DIR pointing at some iPhone photos.
func TestHEIC(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(os.Getenv("HEIC_DIR"), "*.heic"))
	if os.Getenv("HEIC_DIR") == "" || len(files) == 0 {
		t.Skip("set HEIC_DIR to run")
	}
	for _, f := range files {
		m, err := readMedia(f, "photo")
		if err != nil && err != errTooSmall || m.Image == nil && err == nil {
			t.Errorf("%s: %v", f, err)
		}
		t.Log(filepath.Base(f), m.W, m.H, m.Original, err)
	}
}
