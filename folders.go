package main

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The words that keep a folder out unless someone changes them in Settings.
// Scans of private papers don't belong among the photos, or on a photo server.
const privateWords = "tax, taxes, rental, rentals, checkbook, bank, banking, password, passwords, insurance, medical"

// LeaveOut decides which folders are never looked in.
type LeaveOut struct {
	words map[string]bool
	paths map[string]bool // lower case, forward slashes
}

func (l *Library) leaveOut() LeaveOut {
	o := LeaveOut{map[string]bool{}, map[string]bool{}}
	for _, w := range strings.Fields(normalise(l.store.Setting("private_words", privateWords))) {
		o.words[w] = true
	}
	for _, p := range strings.Split(l.store.Setting("left_out", ""), "\n") {
		if p = strings.TrimSpace(p); p != "" {
			o.paths[strings.ToLower(filepath.ToSlash(p))] = true
		}
	}
	return o
}

// skips takes the full stored path, prefixed for sticks ("stick:4:Taxes").
func (o LeaveOut) skips(stored string) bool {
	if o.paths[strings.ToLower(stored)] {
		return true
	}
	name := path.Base(stored)
	if i := strings.LastIndex(name, ":"); i >= 0 {
		name = name[i+1:]
	}
	for _, w := range strings.Fields(normalise(name)) {
		if o.words[w] {
			return true
		}
	}
	return false
}

// Folder is one of her own folders, with something to look at on the front.
type Folder struct {
	Source int64
	Path   string // as stored in copies; "" is the top of a stick
	Name   string
	Count  int // photos in it and everything below
	Covers []string
	Subs   int
	Where  string // only for the "Not sure when" page
}

func (f Folder) Link() string {
	return "/folders?s=" + strconv.FormatInt(f.Source, 10) + "&at=" + url.QueryEscape(f.Path)
}

type folderIndex struct {
	children map[string][]string // "source:dir" -> dirs directly inside
	folders  map[string]*Folder
}

func folderKey(source int64, dir string) string { return strconv.FormatInt(source, 10) + ":" + dir }

// folderTree works her folders out from the photos we know about, so it also
// works for sticks that aren't plugged in.
func (a *App) folderTree() (*folderIndex, error) {
	return a.tree.get(a.store, func() (*folderIndex, error) {
		x := &folderIndex{children: map[string][]string{}, folders: map[string]*Folder{}}
		// First what's directly in each folder, then add those up.
		type place struct {
			source int64
			dir    string
		}
		type tally struct {
			count       int
			favs, plain []string
		}
		here := map[place]*tally{}
		err := a.store.everyCopy("1=1", func(r []string) {
			source, file, hash, ok, fav := atoi(r[0]), r[1], r[2], r[3] == "1", r[4] == "1"
			at := place{source, parent(file)}
			t := here[at]
			if t == nil {
				t = &tally{}
				here[at] = t
			}
			t.count++
			if ok && fav && len(t.favs) < 3 {
				t.favs = append(t.favs, hash)
			} else if ok && !fav && len(t.plain) < 3 {
				t.plain = append(t.plain, hash)
			}
		}, "c.source_id", "c.path", "p.hash", "p.ok", "p.fav")
		if err != nil {
			return nil, err
		}
		places := make([]place, 0, len(here))
		for at := range here {
			places = append(places, at)
		}
		sort.Slice(places, func(i, j int) bool { return places[i].dir < places[j].dir })
		favs := map[*Folder]int{}
		for _, at := range places {
			t := here[at]
			for dir := at.dir; ; dir = parent(dir) {
				key := folderKey(at.source, dir)
				f := x.folders[key]
				if f == nil {
					f = &Folder{Source: at.source, Path: dir, Name: path.Base("/" + dir)}
					x.folders[key] = f
					if dir != "" {
						up := folderKey(at.source, parent(dir))
						x.children[up] = append(x.children[up], dir)
					}
				}
				f.Count += t.count
				// Favorites go in front.
				covers := slices.Concat(f.Covers[:favs[f]], t.favs, f.Covers[favs[f]:], t.plain)
				favs[f] = min(3, favs[f]+len(t.favs))
				f.Covers = covers[:min(3, len(covers))]
				if dir == "" {
					break
				}
			}
		}
		for key, dirs := range x.children {
			sort.Slice(dirs, func(i, j int) bool { return naturalLess(dirs[i], dirs[j]) })
			if f := x.folders[key]; f != nil {
				f.Subs = len(dirs)
			}
		}
		return x, nil
	})
}

func parent(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return ""
	}
	return p[:i]
}

// naturalLess puts "Trip 2" before "Trip 10", as Explorer does.
func naturalLess(a, b string) bool {
	x, y := strings.Fields(normalise(a)), strings.Fields(normalise(b))
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] == y[i] {
			continue
		}
		m, e1 := strconv.Atoi(x[i])
		n, e2 := strconv.Atoi(y[i])
		if e1 == nil && e2 == nil && m != n {
			return m < n
		}
		return x[i] < y[i]
	}
	return len(x) < len(y)
}

// inside lists the folders directly within one.
func (x *folderIndex) inside(source int64, dir string) (out []Folder) {
	for _, d := range x.children[folderKey(source, dir)] {
		out = append(out, *x.folders[folderKey(source, d)])
	}
	return out
}

type Crumb struct{ Name, Link string }

func (a *App) foldersPage(w http.ResponseWriter, r *http.Request) error {
	tree, err := a.folderTree()
	if err != nil {
		return err
	}
	at := r.URL.Query().Get("at")
	source, _ := strconv.ParseInt(r.URL.Query().Get("s"), 10, 64)
	data := map[string]any{"Top": source == 0, "Cloud": int(a.lib.cloud.Load())}
	if source == 0 {
		// The front: everything directly on her Desktop, in Pictures and so on.
		var list []Folder
		for _, root := range a.lib.folders() {
			root = filepath.ToSlash(root)
			list = append(list, tree.inside(a.lib.pcID, root)...)
			if f := tree.folders[folderKey(a.lib.pcID, root)]; f != nil {
				below := 0
				for _, s := range tree.inside(a.lib.pcID, root) {
					below += s.Count
				}
				if f.Count > below { // photos lying loose in it
					loose := *f
					loose.Count, loose.Name = f.Count-below, "Loose in "+f.Name
					list = append(list, loose)
				}
			}
		}
		data["Folders"] = list
		cards, err := a.stickCards()
		if err != nil {
			return err
		}
		data["Sticks"] = cards
		return a.page(w, "folders", "My folders", "folders", "", data)
	}
	src, err := a.store.Source(source)
	if err != nil {
		return err
	}
	here := tree.folders[folderKey(source, at)]
	if here == nil {
		http.Redirect(w, r, "/folders", http.StatusSeeOther)
		return nil
	}
	crumbs := []Crumb{}
	top := "" // don't offer C:/Users as somewhere to go
	for _, root := range a.lib.folders() {
		if root = filepath.ToSlash(root); !src.IsStick() && (at == root || strings.HasPrefix(at, root+"/")) {
			top = root
		}
	}
	for dir := parent(at); at != "" && dir != "" && dir != top && dir != at; dir = parent(dir) {
		crumbs = append(crumbs, Crumb{path.Base(dir), Folder{Source: source, Path: dir}.Link()})
	}
	if src.IsStick() && at != "" {
		crumbs = append(crumbs, Crumb{src.Title(), Folder{Source: source}.Link()})
	}
	crumbs = append(crumbs, Crumb{"My folders", "/folders"})
	slices.Reverse(crumbs)
	here2 := *here
	if at == "" {
		here2.Name = src.Title()
	}
	res, err := a.results(fmt.Sprintf("folder:%d:%s", source, at), 0, true)
	if err != nil {
		return err
	}
	data["Here"], data["Crumbs"], data["Folders"], data["Results"], data["Source"] = here2, crumbs, tree.inside(source, at), res, src
	data["CanLeaveOut"] = at != "" && at != top
	return a.page(w, "folders", here2.Name, "folders", "", data)
}

// inFolder finds photos lying directly in a folder. ok is false if q isn't one.
func inFolder(q string) (Query, bool) {
	rest, ok := strings.CutPrefix(q, "folder:")
	unsure := false
	if !ok {
		rest, ok = strings.CutPrefix(q, "unsure:")
		unsure = ok
	}
	id, dir, ok2 := strings.Cut(rest, ":")
	source, err := strconv.ParseInt(id, 10, 64)
	if !ok || !ok2 || err != nil {
		return Query{}, false
	}
	query := Query{where: []string{"copies>0"}}
	if unsure {
		query.and("", "year=0")
	}
	if dir == "" {
		query.and("", "id IN (SELECT photo_id FROM copies WHERE source_id=? AND INSTR(path,'/')=0)", source)
	} else {
		// '0' is the character after '/', so this is "starts with dir/".
		query.and("", "id IN (SELECT photo_id FROM copies WHERE source_id=? AND path>? AND path<? AND INSTR(SUBSTR(path,?),'/')=0)",
			source, dir+"/", dir+"0", len([]rune(dir))+2)
	}
	return query, true
}

func (a *App) leaveFolderOut(w http.ResponseWriter, r *http.Request) error {
	source, _ := strconv.ParseInt(r.FormValue("s"), 10, 64)
	at := r.FormValue("at")
	src, err := a.store.Source(source)
	if err != nil || at == "" {
		return fmt.Errorf("no such folder: %v", err)
	}
	stored := at
	if src.IsStick() {
		stored = fmt.Sprintf("stick:%d:%s", src.ID, at)
	}
	list := strings.TrimSpace(a.store.Setting("left_out", "") + "\n" + stored)
	if err := a.store.SetSetting("left_out", list); err != nil {
		return err
	}
	if err := a.lib.forgetLeftOut(); err != nil {
		return err
	}
	http.Redirect(w, r, "/folders", http.StatusSeeOther)
	return nil
}

// forgetLeftOut drops anything now left out, including from sticks in a drawer.
func (l *Library) forgetLeftOut() error {
	o := l.leaveOut()
	all, err := l.store.copyRows("1=1")
	if err != nil {
		return err
	}
	roots := map[string]bool{}
	for _, r := range l.folders() {
		roots[filepath.ToSlash(r)] = true
	}
	var gone []Copy
	for _, c := range all {
		prefix := ""
		if c.SourceID != l.pcID {
			prefix = fmt.Sprintf("stick:%d:", c.SourceID)
		}
		for p := c.Path; p != "" && !roots[p]; p = parent(p) {
			if o.skips(prefix + p) {
				gone = append(gone, c)
				break
			}
		}
	}
	if len(gone) == 0 {
		return nil
	}
	return l.store.RemoveCopies(gone)
}
