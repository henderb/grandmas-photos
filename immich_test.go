package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Photos go to Immich while a stick is still being read, even if Immich can't
// tell us people's names.
func TestSendingDoesNotWait(t *testing.T) {
	s := testStore(t)
	l, err := NewLibrary(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "beach.jpg")
	os.WriteFile(file, []byte("a photo"), 0o644)
	if err := s.AddCopy(l.pcID, Found{Hash: "abcd", Kind: "photo", OK: true, Date: day(2001, 2, 3), Path: filepath.ToSlash(file)}); err != nil {
		t.Fatal(err)
	}
	l.jobs[99] = &Job{} // a stick being read
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/people":
			w.WriteHeader(500)
		case r.URL.Path == "/api/assets/bulk-upload-check":
			io.WriteString(w, `{"results":[{"action":"accept"}]}`)
		case r.URL.Path == "/api/assets" && r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			io.WriteString(w, `{"id":"immich-1","status":"created"}`)
			got <- string(b)
		}
	}))
	defer srv.Close()
	im := NewImmich(s, l)
	im.cfg = immichConfig{URL: srv.URL, Key: "k", Send: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { im.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	select {
	case body := <-got:
		if !strings.Contains(body, "a photo") || !strings.Contains(body, "2001-02-0") {
			t.Fatal(body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was sent")
	}
	for range 50 {
		if p, _ := s.Photo(1); p.ImmichID == "immich-1" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("it forgot that the photo was sent")
}
