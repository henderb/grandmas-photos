package main

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

func dataDir() string {
	if d := os.Getenv("PHOTOS_DATA"); d != "" {
		return d
	}
	base, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "GrandmasPhotos")
}

// openLog keeps a small log for whoever looks after the computer.
func openLog(dir string) {
	os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "log.txt")
	if info, err := os.Stat(path); err == nil && info.Size() > 2<<20 {
		os.Rename(path, filepath.Join(dir, "log-old.txt"))
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		log.SetOutput(io.MultiWriter(f, os.Stderr))
	}
}

// serve starts everything and returns the address for our window to open.
func serve(ctx context.Context, dir, listen string) (string, func(), error) {
	// The driver unpacks its native library here. If an earlier run was cut
	// off part way, the leftovers fail its checksum, so clear them and retry.
	engine := filepath.Join(dir, "engine")
	os.Setenv("TURSO_GO_CACHE_DIR", engine)
	checkEngine(engine)
	store, err := OpenStore(dir)
	if err != nil {
		return "", nil, err
	}
	lib, err := NewLibrary(store, dir)
	if err != nil {
		return "", nil, err
	}
	im := NewImmich(store, lib)
	app := NewApp(ctx, store, lib, im)
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	go lib.Run(ctx)
	go im.Run(ctx)
	stop := func() {
		srv.Close()
		for i := 0; i < 50 && lib.Busy(); i++ { // let a photo in hand be finished
			time.Sleep(100 * time.Millisecond)
		}
		store.Close()
	}
	return "http://" + ln.Addr().String() + "/start?key=" + app.token, stop, nil
}

func checkEngine(dir string) {
	marker := filepath.Join(dir, "ok")
	if _, err := os.Stat(marker); err != nil {
		os.RemoveAll(dir)
	}
}

func markEngine(dir string) { os.WriteFile(filepath.Join(dir, "engine", "ok"), nil, 0o644) }
