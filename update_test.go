package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateAndRollBack(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	oldKey, oldURL, oldVersion := updateKey, updateURL, version
	defer func() { updateKey, updateURL, version = oldKey, oldURL, oldVersion }()
	updateKey, version = base64.StdEncoding.EncodeToString(pub), "1"

	program := []byte("version two")
	served := program
	signer := priv
	next := 2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dl/app.exe" {
			w.Write(served)
			return
		}
		sum := sha256.Sum256(program)
		rel, _ := json.Marshal(Release{next, "app.exe", hex.EncodeToString(sum[:]), int64(len(program))})
		out, _ := json.Marshal(signedRelease{rel, ed25519.Sign(signer, append([]byte(signingLabel), rel...))})
		w.Write(out)
	}))
	defer srv.Close()
	updateURL = srv.URL + "/dl/update.json"

	exe := filepath.Join(t.TempDir(), "GrandmasPhotos.exe")
	os.WriteFile(exe, []byte("version one"), 0o755)
	running := func() string { b, _ := os.ReadFile(exe); return string(b) }
	ctx := context.Background()

	_, stranger, _ := ed25519.GenerateKey(nil)
	signer = stranger
	if err := NewUpdater(exe).Check(ctx); err == nil {
		t.Fatal("took an update signed by someone else")
	}
	signer, served = priv, []byte("version tw0")
	if err := NewUpdater(exe).Check(ctx); err == nil {
		t.Fatal("took a damaged download")
	}
	served = program
	if err := NewUpdater(exe).Check(ctx); err != nil {
		t.Fatal(err)
	}
	if running() != "version one" {
		t.Fatal("swapped while running")
	}
	if !NewUpdater(exe).Closing() || running() != "version two" {
		t.Fatal("not swapped on closing")
	}

	// Version two starts, but never gets as far as a healthy window.
	version = "2"
	for i := range 2 {
		if NewUpdater(exe).Starting() {
			t.Fatalf("gave up after %d starts", i)
		}
	}
	if !NewUpdater(exe).Starting() || running() != "version one" {
		t.Fatal("did not go back to the version that works")
	}
	version = "1"
	u := NewUpdater(exe)
	if err := u.Check(ctx); err != nil || u.Ready() != 0 {
		t.Fatal("fetched the broken version again", err)
	}

	// Version three is fine and stays.
	next, program = 3, []byte("version three")
	served = program
	if err := u.Check(ctx); err != nil || !u.Closing() {
		t.Fatal("version three was not taken", err)
	}
	version = "3"
	u = NewUpdater(exe)
	u.Starting()
	u.Healthy()
	for range 5 {
		if NewUpdater(exe).Starting() {
			t.Fatal("rolled back a healthy version")
		}
	}
}
