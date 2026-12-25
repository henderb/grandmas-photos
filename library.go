package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Library watches for sticks, reads what's on them, and remembers it.
// It only ever reads from a stick; nothing on one is changed or deleted.
type Library struct {
	store *Store
	dir   string
	sem   chan struct{} // limits how many photos are decoded at once

	mu       sync.Mutex
	online   map[int64]string // stick source ID -> where it is plugged in
	jobs     map[int64]*Job
	finished map[int64]Finished // what to say about a stick that is done
	numbered map[int64]bool
	pcID     int64
	cloud    atomic.Int64 // photos skipped because only OneDrive has them
	arrivals atomic.Int64 // goes up when there are new photos worth showing
}

type Finished struct {
	Text    string
	At      time.Time
	Trouble bool
	News    bool // found or copied something
}

// Job is work in progress on one stick or on the computer.
type Job struct {
	Copying            bool // making a safe copy, rather than looking
	Total, Done, Added atomic.Int64
	cancel             context.CancelFunc
}

func NewLibrary(store *Store, dir string) (*Library, error) {
	pc, err := store.EnsureSource("computer", "computer", "")
	if err != nil {
		return nil, err
	}
	workers := max(1, min(4, runtime.NumCPU()-1))
	return &Library{store: store, dir: dir, sem: make(chan struct{}, workers),
		online: map[int64]string{}, jobs: map[int64]*Job{}, finished: map[int64]Finished{}, numbered: map[int64]bool{}, pcID: pc.ID}, nil
}

func (l *Library) Run(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	var lastPC time.Time
	go l.slim(ctx)
	for {
		l.checkDrives(ctx)
		if time.Since(lastPC) > 10*time.Minute {
			lastPC = time.Now()
			l.LookAt(ctx, l.pcID)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (l *Library) checkDrives(ctx context.Context) {
	drives, err := listDrives()
	if err != nil {
		log.Printf("drives: %v", err)
		return
	}
	here := map[int64]string{}
	var arrived []int64
	for _, d := range drives {
		l.mu.Lock()
		known := int64(0)
		for id, root := range l.online {
			if root == d.Root+"|"+d.Key {
				known = id
			}
		}
		l.mu.Unlock()
		if known == 0 {
			src, err := l.store.EnsureSource("stick", d.Key, d.Label)
			if err != nil {
				log.Printf("stick %s: %v", d.Root, err)
				continue
			}
			known = src.ID
			if _, twice := here[known]; twice {
				continue // two sticks cloned from one another
			}
			log.Printf("stick %d is at %s", src.Number, d.Root)
			arrived = append(arrived, known)
		}
		here[known] = d.Root + "|" + d.Key
	}
	l.mu.Lock()
	for id := range l.online {
		if _, still := here[id]; !still {
			delete(l.finished, id)
			if j := l.jobs[id]; j != nil {
				j.cancel()
			}
		}
	}
	l.online = here
	l.mu.Unlock()
	for _, id := range arrived {
		l.LookAt(ctx, id)
	}
}

// arrive tells the window there are new photos worth showing.
func (l *Library) arrive() {
	l.store.version.Add(1)
	l.arrivals.Add(1)
}

// Root is where a stick is plugged in, or "" if it isn't.
func (l *Library) Root(id int64) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	root, _, _ := strings.Cut(l.online[id], "|")
	return root
}

func (l *Library) Here(id int64) bool { return id == l.pcID || l.Root(id) != "" }

func (l *Library) Online() []int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []int64{l.pcID}
	for id := range l.online {
		out = append(out, id)
	}
	return out
}

// Busy is true while any stick is being read or copied.
func (l *Library) Busy() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.jobs) > 0
}

// FullPath locates a copy on disk, or returns "" if its stick isn't here.
func (l *Library) FullPath(c Copy) string {
	if c.SourceID == l.pcID {
		return filepath.FromSlash(c.Path)
	}
	if root := l.Root(c.SourceID); root != "" {
		return filepath.Join(root, filepath.FromSlash(c.Path))
	}
	return ""
}

// Find returns the path of any copy that can be opened right now.
func (l *Library) Find(copies []Copy) string {
	for _, c := range copies {
		if p := l.FullPath(c); p != "" {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func (l *Library) start(ctx context.Context, id int64, copying bool, work func(context.Context, *Job) error, done func(*Job) string) {
	ctx, cancel := context.WithCancel(ctx)
	job := &Job{Copying: copying, cancel: cancel}
	l.mu.Lock()
	if l.jobs[id] != nil {
		l.mu.Unlock()
		cancel()
		return
	}
	l.jobs[id] = job
	delete(l.finished, id)
	l.mu.Unlock()
	go func() {
		defer cancel()
		err := work(ctx, job)
		if err != nil && ctx.Err() == nil {
			log.Printf("source %d: %v", id, err)
		}
		msg := done(job)
		if job.Added.Load() > 0 && !copying {
			l.arrive()
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.jobs, id)
		if _, here := l.online[id]; here && ctx.Err() == nil {
			if err != nil {
				msg = "Something went wrong part way through. Unplug it, plug it back in, and I’ll carry on."
				var said sayable
				if errors.As(err, &said) {
					msg = string(said)
				}
			}
			l.finished[id] = Finished{msg, time.Now(), err != nil, copying || job.Added.Load() > 0}
		}
	}()
}

// sayable is an error worded for the person at the screen.
type sayable string

func (s sayable) Error() string { return string(s) }

// LookAt starts reading a stick, or the computer's photo folders.
func (l *Library) LookAt(ctx context.Context, id int64) {
	l.start(ctx, id, false, func(ctx context.Context, j *Job) error { return l.scan(ctx, id, j) }, func(j *Job) string {
		switch n := j.Added.Load(); n {
		case 0:
			return "Nothing new on this one."
		case 1:
			return "I found 1 new photo."
		default:
			return fmt.Sprintf("I found %s new photos.", commas(int(n)))
		}
	})
}

type found struct {
	full, stored string
	size, mtime  int64
	when         time.Time
	again        bool // we've read it before
}

func (l *Library) folders() []string {
	pictures, desktop, downloads := homeFolders()
	var out []string
	for _, f := range strings.Split(l.store.Setting("folders", strings.Join([]string{pictures, desktop, downloads}, "\n")), "\n") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func skipFolder(name string) bool {
	switch strings.ToLower(name) {
	case "$recycle.bin", "system volume information", "appdata", "node_modules", "windows", "program files", "program files (x86)", "programdata", "__macosx", "lost.dir":
		return true
	}
	return strings.HasPrefix(name, ".")
}

// walk lists the photos and videos under root. whole is false if any folder
// could not be read, in which case nothing may be presumed missing. cloud
// counts files that OneDrive keeps online only; opening one would download it.
func walk(ctx context.Context, root string, onStick bool, skip func(stored string) bool) (files []found, cloud int, whole bool) {
	whole = true
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log.Printf("walk: %v", err)
			whole = false
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		stored := p
		if onStick {
			if stored, err = filepath.Rel(root, p); err != nil {
				return nil
			}
		}
		stored = filepath.ToSlash(stored)
		if d.IsDir() {
			if p != root && (skipFolder(d.Name()) || skip(stored)) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") || kindOf(d.Name()) == "" || skip(stored) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			whole = false
			return nil
		}
		if info.Size() < 6000 {
			return nil
		}
		if onlineOnly(info) {
			cloud++
			return nil
		}
		files = append(files, found{full: p, stored: stored, size: info.Size(), mtime: info.ModTime().Unix(), when: info.ModTime()})
		return nil
	})
	return files, cloud, whole && err == nil
}

// sameTime allows for FAT sticks, which round to 2 seconds and shift by an
// hour when the clocks change.
func sameTime(a, b int64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 2 || d >= 3598 && d <= 3602
}

func (l *Library) scan(ctx context.Context, id int64, job *Job) error {
	onStick := id != l.pcID
	roots := l.folders()
	if onStick {
		root := l.Root(id)
		if root == "" {
			return errors.New("stick went away")
		}
		roots = []string{root}
	}
	before, err := l.store.copyRows("source_id=?", id)
	if err != nil {
		return err
	}
	known := make(map[string]Copy, len(before))
	for _, c := range before {
		known[c.Path] = c
	}
	out := l.leaveOut()
	skip := func(stored string) bool {
		if onStick {
			stored = fmt.Sprintf("stick:%d:%s", id, stored)
		}
		return out.skips(stored)
	}
	var files []found
	cloud := 0
	var checked []string // roots we could read in full
	seen := map[string]bool{}
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			if onStick {
				return err
			}
			continue
		}
		list, inCloud, whole := walk(ctx, root, onStick, skip)
		cloud += inCloud
		if whole {
			checked = append(checked, filepath.ToSlash(root))
		}
		for _, f := range list {
			if !seen[f.stored] {
				seen[f.stored] = true
				files = append(files, f)
			}
		}
	}
	if !onStick {
		l.cloud.Store(int64(cloud))
	}
	var todo []found
	for _, f := range files {
		c, ok := known[f.stored]
		if f.again = ok; !ok || c.Size != f.size || !sameTime(c.Mtime, f.mtime) {
			todo = append(todo, f)
		}
	}
	job.Total.Store(int64(len(todo)))
	var wg sync.WaitGroup
	var failMu sync.Mutex
	var failure error
	for _, f := range todo {
		if ctx.Err() != nil {
			break
		}
		l.sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-l.sem; wg.Done() }()
			if err := l.take(id, f, job); err != nil {
				log.Printf("%s: %v", f.full, err)
				var storeErr storeError
				if errors.As(err, &storeErr) {
					failMu.Lock()
					failure = err
					failMu.Unlock()
				}
			}
			job.Done.Add(1)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if failure != nil {
		return failure
	}
	// Only believe a file is gone if we read its whole stick and it's still here.
	if onStick {
		if _, err := os.ReadDir(roots[0]); err != nil {
			return err
		}
	}
	var gone []Copy
	for path, c := range known {
		if seen[path] {
			continue
		}
		if onStick && len(checked) == 1 {
			gone = append(gone, c)
			continue
		}
		covered, wanted := false, false
		for _, r := range checked {
			covered = covered || strings.HasPrefix(path, strings.TrimSuffix(r, "/")+"/")
		}
		for _, r := range roots {
			wanted = wanted || strings.HasPrefix(path, strings.TrimSuffix(filepath.ToSlash(r), "/")+"/")
		}
		if !onStick && (covered || !wanted) {
			gone = append(gone, c)
		}
	}
	if len(gone) > 0 {
		if err := l.store.RemoveCopies(gone); err != nil {
			return err
		}
	}
	_, err = l.store.db.Exec("UPDATE sources SET last_scan=? WHERE id=?", now(), id)
	return err
}

type storeError struct{ error }

func (l *Library) thumbPath(hash string) string {
	return filepath.Join(l.dir, "previews", hash[:2], hash+".t.jpg")
}

// slim clears out the big previews that versions 1 to 4 kept, and shrinks their
// thumbnails. It starts over, quickly, if the app is closed part way.
func (l *Library) slim(ctx context.Context) {
	if l.store.Setting("slim", "") == "1" {
		return
	}
	var freed int64
	each := func(suffix string, fn func(path string) error) error {
		return filepath.WalkDir(filepath.Join(l.dir, "previews"), func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, suffix) {
				return nil
			}
			before, err := os.Stat(p)
			if err != nil {
				return nil
			}
			if err := fn(p); err != nil {
				log.Printf("slim %s: %v", p, err)
				return nil
			}
			freed += before.Size()
			if after, err := os.Stat(p); err == nil {
				freed -= after.Size()
			}
			return nil
		})
	}
	err := each(".p.jpg", os.Remove) // the big ones first
	if err == nil {
		err = each(".t.jpg", shrinkThumb)
	}
	if err != nil {
		log.Printf("slim: %v", err)
		return
	}
	log.Printf("slim: freed %d MB", freed>>20)
	l.store.SetSetting("slim", "1")
}

func shrinkThumb(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if c, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil || max(c.Width, c.Height) <= thumbSize {
		return err
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return err
	}
	return writeJPEG(path, shrink(img, thumbSize), thumbQuality)
}

// number makes sure a stick with photos on it has its number.
func (l *Library) number(id int64) error {
	l.mu.Lock()
	done := l.numbered[id]
	l.numbered[id] = true
	l.mu.Unlock()
	if done || id == l.pcID {
		return nil
	}
	return l.store.NumberStick(id)
}

// take reads one file and adds it to the catalogue.
func (l *Library) take(id int64, f found, job *Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	kind := kindOf(f.full)
	m, err := readMedia(f.full, kind)
	if errors.Is(err, errTooSmall) {
		return nil
	}
	if err != nil {
		return err
	}
	out := Found{Hash: m.Hash, Kind: kind, W: m.W, H: m.H, Caption: m.Caption,
		Path: f.stored, SearchPath: searchPath(f.stored), Size: f.size, Mtime: f.mtime,
		Date: bestDate(m.Original, m.Edited, f.stored, f.when), Scanned: m.Scanned}
	if m.HasGPS {
		out.Place = placeName(m.Lat, m.Lon)
	}
	if m.Image != nil {
		// Small pictures are what let her look through a stick that's in a drawer.
		if _, err := os.Stat(l.thumbPath(m.Hash)); err != nil || isHEIC(f.full) {
			if freeSpace(l.dir) < 1<<30 {
				return storeError{sayable("This computer is almost full, so I had to stop. Someone will need to make some room on it.")}
			}
			if err := writeJPEG(l.thumbPath(m.Hash), m.Image, thumbQuality); err != nil {
				return storeError{err}
			}
		}
		out.OK = true
	}
	if err := l.store.AddCopy(id, out); err != nil {
		return storeError{err}
	}
	if err := l.number(id); err != nil {
		return storeError{err}
	}
	if !f.again && job.Added.Add(1) == 40 {
		l.arrive() // show the first screenful without waiting for the rest
	}
	return nil
}

// SaveCopy puts one photo in Pictures\Saved photos and returns where.
func (l *Library) SaveCopy(from string) (string, error) {
	pictures, _, _ := homeFolders()
	dir := filepath.Join(pictures, "Saved photos")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	to := freeName(filepath.Join(dir, filepath.Base(from)), from)
	if to == "" {
		return filepath.Join(dir, filepath.Base(from)), nil
	}
	return to, copyFile(from, to)
}

// freeName avoids overwriting: "beach.jpg", then "beach (2).jpg". It returns ""
// when the same file is already there.
func freeName(to, from string) string {
	src, err := os.Stat(from)
	if err != nil {
		return to
	}
	ext := filepath.Ext(to)
	base := strings.TrimSuffix(to, ext)
	for i := 1; ; i++ {
		try := to
		if i > 1 {
			try = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		have, err := os.Stat(try)
		if err != nil {
			return try
		}
		if have.Size() == src.Size() && sameTime(have.ModTime().Unix(), src.ModTime().Unix()) {
			return ""
		}
	}
}

// KeepSafeCopy copies everything on a stick that isn't already on the computer.
func (l *Library) KeepSafeCopy(ctx context.Context, src Source) {
	name := src.Title()
	if src.Name != "" {
		name += " - " + safeName(src.Name)
	}
	pictures, _, _ := homeFolders()
	dest := filepath.Join(pictures, "Copied from sticks", name)
	l.start(ctx, src.ID, true, func(ctx context.Context, j *Job) error {
		all, err := l.store.copyRows("source_id=? AND photo_id NOT IN (SELECT photo_id FROM copies WHERE source_id=?) ORDER BY path", src.ID, l.pcID)
		if err != nil {
			return err
		}
		var need int64
		for _, c := range all {
			need += c.Size
		}
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return err
		}
		if free := freeSpace(dest); need+(2<<30) > free {
			return sayable("There isn’t enough room on this computer to copy this stick, so I haven’t copied anything.")
		}
		j.Total.Store(int64(len(all)))
		failed := 0
		for _, c := range all {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			from := l.FullPath(c)
			if from == "" {
				return errors.New("stick went away")
			}
			to := filepath.Join(dest, filepath.FromSlash(c.Path))
			err := os.MkdirAll(filepath.Dir(to), 0o755)
			if err == nil {
				if to = freeName(to, from); to != "" {
					err = copyFile(from, to)
				}
			}
			if err != nil {
				log.Printf("safe copy %s: %v", from, err)
				failed++
			} else {
				j.Added.Add(1)
			}
			j.Done.Add(1)
		}
		if failed > 0 {
			return sayable(fmt.Sprintf("I copied %s, but %s could not be read. The stick may be wearing out.", plural(int(j.Added.Load()), "photo"), plural(failed, "photo")))
		}
		return nil
	}, func(j *Job) string {
		go l.LookAt(ctx, l.pcID)
		if j.Added.Load() == 0 {
			return "Everything on this stick was already on the computer."
		}
		return fmt.Sprintf("%s copied safely to this computer, in your Pictures folder.", plural(int(j.Added.Load()), "photo"))
	})
}

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimRight(strings.TrimSpace(s), ".")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return commas(n) + " " + word + "s"
}

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
