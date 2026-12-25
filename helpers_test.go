package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func removeBackups(dir string) { os.RemoveAll(filepath.Join(dir, "backups")) }

func junk(t *testing.T, dir string) {
	t.Helper()
	os.Remove(filepath.Join(dir, "photos.db-wal"))
	if err := os.WriteFile(filepath.Join(dir, "photos.db"), bytes.Repeat([]byte("junk"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
}
