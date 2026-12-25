//go:build !windows

package main

import (
	"image"
	"os"
	"os/exec"
	"path/filepath"
)

// Away from Windows (development only) each folder inside FAKE_STICKS is a stick.
func listDrives() ([]Drive, error) {
	dir := os.Getenv("FAKE_STICKS")
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	var out []Drive
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, Drive{Root: filepath.Join(dir, e.Name()), Key: "fake-" + e.Name(), Label: e.Name()})
		}
	}
	return out, err
}

func freeSpace(string) int64                 { return 1 << 40 }
func onlineOnly(os.FileInfo) bool            { return false }
func openFile(p string) error                { return exec.Command("xdg-open", p).Start() }
func showInFolder(p string) error            { return exec.Command("xdg-open", filepath.Dir(p)).Start() }
func protect(b []byte) ([]byte, error)       { return b, nil }
func unprotect(b []byte) ([]byte, error)     { return b, nil }
func shellThumbnail(string, int) image.Image { return nil }

func homeFolders() (pictures, desktop, downloads string) {
	home, _ := os.UserHomeDir()
	if h := os.Getenv("FAKE_HOME"); h != "" {
		home = h
	}
	return filepath.Join(home, "Pictures"), filepath.Join(home, "Desktop"), filepath.Join(home, "Downloads")
}
