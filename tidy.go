package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Tidying moves photo folders off the desktop and into Pictures. It is the one
// thing here that moves her files, so it is careful: only folders someone
// ticked, only by renaming on the same disk (all or nothing, never a copy),
// never over something that's already there, and it can be undone.

type move struct{ From, To string }

const tidyName = "From the desktop"

func (l *Library) moves() (list []move) {
	json.Unmarshal([]byte(l.store.Setting("tidied", "[]")), &list)
	return list
}

func (l *Library) saveMoves(list []move) error {
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return l.store.SetSetting("tidied", string(raw))
}

// hold keeps the scanner off the computer's folders while they're moving.
func (l *Library) hold() (release func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.jobs[l.pcID] != nil {
		return nil, false
	}
	l.jobs[l.pcID] = &Job{cancel: func() {}}
	return func() {
		l.mu.Lock()
		delete(l.jobs, l.pcID)
		l.mu.Unlock()
	}, true
}

var errBusy = sayable("I’m still looking through this computer. Please try again when that’s finished.")

// Tidy moves the named desktop folders and says which could not be moved.
func (l *Library) Tidy(names []string) (moved int, stuck []string, err error) {
	release, ok := l.hold()
	if !ok {
		return 0, nil, errBusy
	}
	defer release()
	pictures, desktop, _ := homeFolders()
	if pictures == "" || desktop == "" {
		return 0, nil, errors.New("no Pictures or Desktop folder")
	}
	dest := filepath.Join(pictures, tidyName)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return 0, nil, err
	}
	if err := l.lookIn(dest); err != nil {
		return 0, nil, err
	}
	for _, name := range names {
		if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
			continue
		}
		m := move{filepath.Join(desktop, name), filepath.Join(dest, name)}
		// Write it down first, so it can be put back whatever happens next.
		if err := l.saveMoves(append(l.moves(), m)); err != nil {
			return moved, stuck, err
		}
		if err := l.shift(m); err != nil {
			log.Printf("tidy %s: %v", name, err)
			stuck = append(stuck, name)
			list := l.moves()
			if err := l.saveMoves(list[:len(list)-1]); err != nil {
				return moved, stuck, err
			}
			continue
		}
		moved++
	}
	return moved, stuck, nil
}

// PutBack undoes every move that can still be undone.
func (l *Library) PutBack() (moved int, stuck []string, err error) {
	release, ok := l.hold()
	if !ok {
		return 0, nil, errBusy
	}
	defer release()
	var left []move
	for _, m := range l.moves() {
		if _, err := os.Lstat(m.To); os.IsNotExist(err) {
			continue // she has since moved or deleted it herself
		}
		if err := l.shift(move{m.To, m.From}); err != nil {
			log.Printf("put back %s: %v", m.From, err)
			stuck = append(stuck, filepath.Base(m.From))
			left = append(left, m)
			continue
		}
		moved++
	}
	return moved, stuck, l.saveMoves(left)
}

func (l *Library) shift(m move) error {
	info, err := os.Lstat(m.From)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("not an ordinary folder")
	}
	if _, err := os.Lstat(m.To); !os.IsNotExist(err) {
		return fmt.Errorf("there is already something at %s", m.To)
	}
	if err := os.Rename(m.From, m.To); err != nil {
		return err
	}
	// Tell the catalogue, so nothing has to be read again.
	from, to := filepath.ToSlash(m.From), filepath.ToSlash(m.To)
	defer l.store.version.Add(1)
	if _, err := l.store.db.Exec("UPDATE copies SET path=?||SUBSTR(path,?) WHERE source_id=? AND path>? AND path<?",
		to, len([]rune(from))+1, l.pcID, from+"/", from+"0"); err != nil {
		log.Printf("tidy: the next look around will sort this out: %v", err)
	}
	lines := strings.Split(l.store.Setting("left_out", ""), "\n")
	for i, p := range lines {
		if slash := filepath.ToSlash(strings.TrimSpace(p)); strings.HasPrefix(slash, from+"/") {
			lines[i] = to + slash[len(from):]
		}
	}
	return l.store.SetSetting("left_out", strings.Join(lines, "\n"))
}

// lookIn makes sure a folder is one we look in.
func (l *Library) lookIn(dir string) error {
	list := l.folders()
	for _, f := range list {
		if rel, err := filepath.Rel(f, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
	}
	return l.store.SetSetting("folders", strings.Join(append(list, dir), "\n"))
}

func (a *App) tidy(w http.ResponseWriter, r *http.Request) error { return a.showTidy(w, "") }

func (a *App) showTidy(w http.ResponseWriter, said string) error {
	tree, err := a.folderTree()
	if err != nil {
		return err
	}
	pictures, desktop, _ := homeFolders()
	return a.page(w, "tidy", "Tidy the desktop", "folders", "", map[string]any{
		"Folders": tree.inside(a.lib.pcID, filepath.ToSlash(desktop)), "Moved": len(a.lib.moves()), "Said": said,
		"OneDrive": inOneDrive(pictures) && inOneDrive(desktop),
	})
}

func (a *App) doTidy(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	moved, stuck, err := a.lib.Tidy(slices.Clone(r.PostForm["folder"]))
	return a.tidied(w, moved, stuck, err, "moved into Pictures")
}

func (a *App) putBack(w http.ResponseWriter, r *http.Request) error {
	moved, stuck, err := a.lib.PutBack()
	return a.tidied(w, moved, stuck, err, "put back on the desktop")
}

func (a *App) tidied(w http.ResponseWriter, moved int, stuck []string, err error, what string) error {
	var said sayable
	if errors.As(err, &said) {
		return a.showTidy(w, string(said))
	} else if err != nil {
		return err
	}
	text := plural(moved, "folder") + " " + what + "."
	if len(stuck) > 0 {
		text += " These stayed where they are, because something is using them or the name is taken: " + strings.Join(stuck, ", ") + "."
	}
	return a.showTidy(w, text)
}

func inOneDrive(dir string) bool {
	return strings.Contains(strings.ToLower(filepath.ToSlash(dir))+"/", "/onedrive")
}
