package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Set by release.sh. Without updateURL (development builds) updating is off.
var (
	version   = "0" // a number that only goes up
	updateURL = ""
)

// The other half of this key signs releases and never leaves the developer's
// computer, so whoever controls the download site still can't ship an update.
//
//go:embed update.pub
var updateKey string

type Release struct {
	Version int    `json:"version"`
	File    string `json:"file"` // relative to update.json
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

type signedRelease struct {
	Release   []byte `json:"release"` // the exact bytes that were signed
	Signature []byte `json:"signature"`
}

// The label keeps a signature made for this from meaning anything elsewhere.
const signingLabel = "grandmas-photos-update-v1\n"

func openRelease(raw []byte, key string) (Release, error) {
	var s signedRelease
	var r Release
	if err := json.Unmarshal(raw, &s); err != nil {
		return r, err
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return r, errors.New("no usable update key in this build")
	}
	if !ed25519.Verify(pub, append([]byte(signingLabel), s.Release...), s.Signature) {
		return r, errors.New("the update is not signed by us")
	}
	return r, json.Unmarshal(s.Release, &r)
}

// Updater keeps three files beside each other:
//
//	GrandmasPhotos.exe      the one that runs
//	GrandmasPhotos.new.exe  downloaded and checked, waiting for the app to close
//	GrandmasPhotos.old.exe  the one before, in case the new one won't start
type Updater struct {
	exe   string
	mu    sync.Mutex
	state updateState
}

type updateState struct {
	Trying   int    `json:"trying"`   // the version being tried out, 0 when settled
	Attempts int    `json:"attempts"` // how often it has been started
	Bad      []int  `json:"bad"`      // versions that wouldn't start; never tried again
	Ready    int    `json:"ready"`    // version waiting in .new.exe
	SHA256   string `json:"sha256"`
}

func NewUpdater(exe string) *Updater {
	u := &Updater{exe: exe}
	if raw, err := os.ReadFile(u.path("update.json")); err == nil {
		json.Unmarshal(raw, &u.state)
	}
	return u
}

func (u *Updater) path(name string) string { return filepath.Join(filepath.Dir(u.exe), name) }
func (u *Updater) side(kind string) string {
	return strings.TrimSuffix(u.exe, ".exe") + "." + kind + ".exe"
}

func (u *Updater) save() error {
	raw, _ := json.Marshal(u.state)
	tmp := u.path("update.json.part")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, u.path("update.json"))
}

func current() int { n, _ := strconv.Atoi(version); return n }

func (u *Updater) Ready() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state.Ready > current() {
		return u.state.Ready
	}
	return 0
}

// Starting runs before anything else. It reports true if a different version
// is now in place and should be started instead of this one.
func (u *Updater) Starting() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state.Trying == current() && u.state.Trying != 0 {
		if u.state.Attempts >= 2 {
			// It has started twice and never got as far as showing a window.
			if _, err := os.Stat(u.side("old")); err == nil {
				log.Printf("update: version %d will not start; going back", current())
				u.state.Bad = append(u.state.Bad, current())
				u.state.Trying, u.state.Attempts = 0, 0
				u.save()
				os.Remove(u.side("bad"))
				if os.Rename(u.exe, u.side("bad")) == nil {
					if os.Rename(u.side("old"), u.exe) == nil {
						return true
					}
					os.Rename(u.side("bad"), u.exe)
				}
			}
			return false
		}
		u.state.Attempts++
		u.save()
		return false
	}
	return u.swap()
}

// Closing puts a waiting update in place so the next start is the new version.
func (u *Updater) Closing() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.swap()
}

func (u *Updater) swap() bool {
	if u.state.Ready <= current() {
		return false
	}
	next := u.side("new")
	ready := u.state.Ready
	want := u.state.SHA256
	u.state.Ready, u.state.SHA256 = 0, ""
	if sum, err := fileSHA(next); err != nil || sum != want {
		os.Remove(next)
		u.save()
		return false
	}
	os.Remove(u.side("old"))
	// Windows lets a running program be renamed, just not overwritten.
	if err := os.Rename(u.exe, u.side("old")); err != nil {
		log.Printf("update: %v", err)
		return false
	}
	if err := os.Rename(next, u.exe); err != nil {
		log.Printf("update: %v", err)
		os.Rename(u.side("old"), u.exe)
		return false
	}
	u.state.Trying, u.state.Attempts = ready, 0
	u.save()
	log.Printf("update: version %d is in place", ready)
	return true
}

// Healthy is called once the window has shown something and stayed up.
func (u *Updater) Healthy() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state.Trying == current() && u.state.Trying != 0 {
		u.state.Trying, u.state.Attempts = 0, 0
		u.save()
		log.Printf("update: version %d is working", current())
	}
}

func (u *Updater) Run(ctx context.Context) {
	if updateURL == "" {
		return
	}
	wait := 30 * time.Second // let the window open first
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 6 * time.Hour
		if err := u.Check(ctx); err != nil {
			log.Printf("update check: %v", err)
			wait = 30 * time.Minute
		}
	}
}

func (u *Updater) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	raw, err := fetch(ctx, updateURL, 64<<10)
	if err != nil {
		return err
	}
	defer raw.Close()
	body, err := io.ReadAll(raw)
	if err != nil {
		return err
	}
	r, err := openRelease(body, updateKey)
	if err != nil {
		return err
	}
	u.mu.Lock()
	skip := r.Version <= current() || r.Version == u.state.Ready
	for _, b := range u.state.Bad {
		skip = skip || b == r.Version
	}
	u.mu.Unlock()
	if skip {
		return nil
	}
	if r.Size <= 0 || r.Size > 300<<20 {
		return fmt.Errorf("odd size %d", r.Size)
	}
	base, err := url.Parse(updateURL)
	if err != nil {
		return err
	}
	file, err := base.Parse(r.File)
	if err != nil {
		return err
	}
	in, err := fetch(ctx, file.String(), r.Size)
	if err != nil {
		return err
	}
	defer in.Close()
	part := u.path("download.part")
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	defer os.Remove(part)
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), in)
	if e := out.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != r.SHA256 {
		return errors.New("the download was damaged")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	os.Remove(u.side("new"))
	if err := os.Rename(part, u.side("new")); err != nil {
		return err
	}
	u.state.Ready, u.state.SHA256 = r.Version, r.SHA256
	log.Printf("update: version %d is ready for the next start", r.Version)
	return u.save()
}

func fetch(ctx context.Context, from string, limit int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", from, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%s: %s", from, res.Status)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(res.Body, limit), res.Body}, nil
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}
