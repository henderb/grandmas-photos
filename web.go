package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"html/template"
	"image/jpeg"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed static views.html
var files embed.FS

const appName = "Grandma’s Photos"

// App serves the screens to our own window, and to nothing else.
type App struct {
	ctx    context.Context
	store  *Store
	lib    *Library
	immich *Immich
	tree   remembered[*folderIndex]
	unsure remembered[[]Folder]
	token  string
	views  *template.Template

	mu    sync.Mutex
	lists map[string]listing // the order photos were last shown in, per search
}

func NewApp(ctx context.Context, store *Store, lib *Library, im *Immich) *App {
	raw := make([]byte, 24)
	rand.Read(raw)
	a := &App{ctx: ctx, store: store, lib: lib, immich: im, token: hex.EncodeToString(raw), lists: map[string]listing{}}
	a.views = template.Must(template.New("").Funcs(template.FuncMap{
		"stick": stickPicture, "commas": commas, "plural": plural, "when": whenText, "months": monthNames, "ago": ago,
		"q": url.QueryEscape, "colors": func() []string { return stickColours }, "app": func() string { return appName },
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
			return m
		},
	}).ParseFS(files, "views.html"))
	return a
}

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r); err != nil {
				if r.Context().Err() == nil {
					log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
				}
				http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
			}
		})
	}
	static := http.FileServerFS(files)
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) { static.ServeHTTP(w, r) })
	handle("GET /{$}", a.home)
	handle("GET /photos", a.photos)
	handle("GET /photos/smart", a.smart)
	handle("GET /view/{id}", a.view)
	handle("GET /view/{id}/where", a.where)
	handle("POST /view/{id}/fav", a.fav)
	handle("POST /view/{id}/note", a.note)
	handle("POST /view/{id}/date", a.date)
	handle("POST /view/{id}/save", a.save)
	handle("POST /view/{id}/open", a.open)
	handle("POST /view/{id}/folder", a.folder)
	handle("GET /thumb/{hash}", a.picture)
	handle("GET /full/{id}", a.full)
	handle("GET /status", a.status)
	handle("GET /progress/{id}", a.progress)
	handle("GET /folders", a.foldersPage)
	handle("POST /folders/leaveout", a.leaveFolderOut)
	handle("GET /unsure", a.unsurePage)
	handle("POST /unsure/date", a.dateFolder)
	handle("POST /unsure/undo", a.undoDates)
	handle("GET /tidy", a.tidy)
	handle("POST /tidy", a.doTidy)
	handle("POST /tidy/back", a.putBack)
	handle("GET /sticks", a.sticks)
	handle("GET /sticks/labels", a.labels)
	handle("GET /sticks/{id}", a.editStick)
	handle("POST /sticks/{id}", a.saveStick)
	handle("POST /sticks/{id}/forget", a.forgetStick)
	handle("GET /settings", a.settings)
	handle("POST /settings", a.saveSettings)
	handle("POST /settings/immich", a.saveImmich)
	handle("POST /settings/immich/off", a.immichOff)
	handle("GET /settings/immich/status", a.immichStatus)
	handle("POST /look", a.look)

	// Other programs and websites on this computer must not be able to read
	// the photos, so only our window, which knows the token, gets in.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := strings.Cut(r.Host, ":")
		if host != "127.0.0.1" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if k := r.URL.Query().Get("key"); k != "" && r.URL.Path == "/start" && a.ours(k) {
			http.SetCookie(w, &http.Cookie{Name: "photos", Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if c, err := r.Cookie("photos"); err != nil || !a.ours(c.Value) {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		if !strings.HasPrefix(r.URL.Path, "/thumb/") {
			h.Set("Cache-Control", "no-store")
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *App) ours(k string) bool { return subtle.ConstantTimeCompare([]byte(k), []byte(a.token)) == 1 }

func (a *App) render(w http.ResponseWriter, name string, data any) error {
	var b bytes.Buffer
	if err := a.views.ExecuteTemplate(&b, name, data); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err := b.WriteTo(w)
	return err
}

// Page is what every full screen needs.
type Page struct {
	Title, Tab, Q string
	Big           bool
	Body          any
}

func (a *App) page(w http.ResponseWriter, name, title, tab, q string, body any) error {
	return a.render(w, name, Page{Title: title, Tab: tab, Q: q, Big: a.store.Setting("text", "") == "big", Body: body})
}

func id(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return n
}

// ---- browsing ----

func (a *App) home(w http.ResponseWriter, r *http.Request) error {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	today := time.Now()
	var onThisDay int
	a.store.db.QueryRow("SELECT COUNT(*) FROM photos WHERE copies>0 AND md=? AND date_rank>=? AND year<?", int(today.Month())*100+today.Day(), rankName, today.Year()).Scan(&onThisDay)
	results, err := a.results(q, 0, true)
	if err != nil {
		return err
	}
	return a.page(w, "home", appName, "photos", q, map[string]any{"OnThisDay": onThisDay, "Results": results})
}

const pageSize = 80

type Tile struct {
	Photo
	Ratio   string
	Name    string // if someone named the file
	Alike   int    // how many near-identical shots this one stands for
	Heading string // set on the first photo of each month
	Sticks  []Source
	OnPC    bool
	Here    bool // can be opened full size right now
}

type Results struct {
	Q, List       string // List names the saved order, for Back and Next
	Total         int
	Labels, Fixed []string
	Tiles         []Tile
	First         bool
	Next          int  // offset of the next page, 0 if none
	Folder        bool // showing one of her folders, which has its own heading
	NoPhotosAtAll bool
	Smart         string      // words to try on Immich
	SmartInstead  bool        // too many results to put them underneath
	Shelf         []YearCount // the front page
	Before, After int         // neighbouring years, when looking at one
	Months        []MonthLink
}

type MonthLink struct{ Name, Q string }

func (a *App) photos(w http.ResponseWriter, r *http.Request) error {
	from, _ := strconv.Atoi(r.URL.Query().Get("from"))
	res, err := a.results(strings.TrimSpace(r.URL.Query().Get("q")), from, from == 0)
	if err != nil {
		return err
	}
	return a.render(w, "results", res)
}

func (a *App) results(q string, from int, fresh bool) (*Results, error) {
	res := &Results{Q: q, List: "q:" + q, First: from == 0}
	if q == "" {
		var err error
		res.Shelf, err = a.store.YearShelf()
		res.NoPhotosAtAll = len(res.Shelf) == 0
		return res, err
	}
	found := a.list(res.List)
	if fresh || found.ids == nil {
		sources, err := a.store.Sources()
		if err != nil {
			return nil, err
		}
		query, folder := inFolder(q)
		if res.Folder = folder; !folder {
			query = a.store.Parse(q, sources)
		}
		if found, err = a.store.find(query, a.store.Setting("stack", "1") == "1"); err != nil {
			return nil, err
		}
		a.remember(res.List, found)
		res.Labels, res.Fixed = query.Labels, query.Fixed
		if a.immich.Config().On() && len(query.Visual) > 0 {
			res.Smart = strings.Join(query.Visual, " ")
			res.SmartInstead = len(found.ids) > pageSize
		}
	}
	ids := found.ids
	res.Total = found.total
	if y, err := strconv.Atoi(q); err == nil && len(q) == 4 && from == 0 {
		years, err := a.store.YearShelf() // newest first
		if err != nil {
			return nil, err
		}
		for _, other := range years {
			if other.Year > y {
				res.After = other.Year
			} else if other.Year < y && res.Before == 0 {
				res.Before = other.Year
			}
		}
		months, err := a.store.Months(y)
		if err != nil {
			return nil, err
		}
		for _, m := range months {
			res.Months = append(res.Months, MonthLink{time.Month(m).String(), fmt.Sprintf("%s %d", time.Month(m), y)})
		}
	}
	end := min(from+pageSize, len(ids))
	if from >= end {
		return res, nil
	}
	if end < len(ids) {
		res.Next = end
	}
	start := max(0, from-1) // one earlier, to know whether the month changes
	tiles, err := a.tiles(ids[start:end], true)
	if err != nil {
		return nil, err
	}
	if from > start && len(tiles) > 0 {
		tiles = tiles[1:]
	}
	for i := range tiles {
		tiles[i].Alike = len(found.stacks[tiles[i].ID])
	}
	res.Tiles = tiles
	return res, nil
}

func (a *App) list(name string) listing {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lists[name]
}

func (a *App) remember(name string, l listing) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.lists) > 40 {
		clear(a.lists)
	}
	if l.ids == nil {
		l.ids = []int64{}
	}
	a.lists[name] = l
}

func (a *App) tiles(ids []int64, headings bool) ([]Tile, error) {
	photos, err := a.store.Photos(ids)
	if err != nil {
		return nil, err
	}
	copies, err := a.store.CopiesFor(ids)
	if err != nil {
		return nil, err
	}
	sources, err := a.sourceMap()
	if err != nil {
		return nil, err
	}
	out := make([]Tile, 0, len(photos))
	last := ""
	for _, p := range photos {
		t := Tile{Photo: p, Ratio: "1.4"}
		if p.W > 0 && p.H > 0 {
			t.Ratio = fmt.Sprintf("%.3f", min(2.4, max(0.62, float64(p.W)/float64(p.H))))
		}
		_, t.Name = bestCopy(copies[p.ID])
		t.Sticks, t.OnPC, t.Here = a.homes(copies[p.ID], sources)
		if h := monthText(p); headings && h != last {
			t.Heading, last = h, h
		}
		out = append(out, t)
	}
	return out, nil
}

func (a *App) sourceMap() (map[int64]Source, error) {
	all, err := a.store.Sources()
	m := map[int64]Source{}
	for _, s := range all {
		m[s.ID] = s
	}
	return m, err
}

// homes says which sticks hold a photo, plugged-in ones first.
func (a *App) homes(copies []Copy, sources map[int64]Source) (sticks []Source, onPC, here bool) {
	seen := map[int64]bool{}
	for _, c := range copies {
		if seen[c.SourceID] {
			continue
		}
		seen[c.SourceID] = true
		if c.SourceID == a.lib.pcID {
			onPC, here = true, true
		} else if s, ok := sources[c.SourceID]; ok {
			sticks = append(sticks, s)
			here = here || a.lib.Here(s.ID)
		}
	}
	slices.SortStableFunc(sticks, func(x, y Source) int {
		if hx, hy := a.lib.Here(x.ID), a.lib.Here(y.ID); hx != hy {
			if hx {
				return -1
			}
			return 1
		}
		return x.Number - y.Number
	})
	return
}

// smart is the slower second opinion: photos that look like the words typed.
func (a *App) smart(w http.ResponseWriter, r *http.Request) error {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	sources, err := a.store.Sources()
	if err != nil {
		return err
	}
	query := a.store.Parse(q, sources)
	res := &Results{Q: q, List: "smart:" + q, First: true, Smart: strings.Join(query.Visual, " ")}
	size := 60
	if len(query.strict) > 1 {
		size = 1000 // most guesses will be ruled out by the year, stick or person
	}
	assets, err := a.immich.Smart(r.Context(), res.Smart, size)
	if err != nil {
		if r.Context().Err() != nil {
			return nil
		}
		log.Printf("smart search: %v", err)
		return a.render(w, "smart", map[string]any{"Failed": true, "R": res})
	}
	ids, err := a.store.SearchImmich(query, assets)
	if err != nil {
		return err
	}
	already := map[int64]bool{}
	seen := a.list("q:" + q)
	for _, x := range seen.ids {
		already[x] = true
	}
	for x := range seen.shown {
		already[x] = true
	}
	fresh := ids[:0:0]
	for _, x := range ids {
		if !already[x] && len(fresh) < 24 {
			fresh = append(fresh, x)
		}
	}
	a.remember(res.List, listing{ids: fresh, total: len(fresh)})
	res.Total = len(fresh)
	if res.Tiles, err = a.tiles(fresh, false); err != nil {
		return err
	}
	return a.render(w, "smart", map[string]any{"R": res})
}

// ---- looking at one photo ----

type View struct {
	Photo
	List       string
	Prev, Next int64
	Pos, Total int
	When       string
	DateInput  string
	FileName   string
	Lead       int64   // the one standing for its stack
	Alike      []Photo // that stack, in the order taken
	Unsure     bool
	FileDate   string
	InFolder   *Crumb
	Where      Where
}

type Where struct {
	PhotoID  int64
	Kind     string
	OnPC     bool
	Here     *Source  // a stick holding it that is plugged in
	Get      *Source  // the stick to fetch
	Also     []Source // others that have it too
	OnImmich bool
	Version  string
	Seen     string
}

func (a *App) view(w http.ResponseWriter, r *http.Request) error {
	p, err := a.store.Photo(id(r))
	if err != nil {
		return err
	}
	v := View{Photo: p, List: r.URL.Query().Get("list"), When: whenText(p), DateInput: p.Taken[:10]}
	found := a.list(v.List)
	ids := found.ids
	v.Lead = found.lead(p.ID)
	if stack := found.stacks[v.Lead]; len(stack) > 1 {
		if v.Alike, err = a.store.Photos(stack); err != nil {
			return err
		}
	}
	v.Unsure = p.Date().Unsure()
	if v.Unsure {
		v.FileDate = parseTaken(p).Format("January 2006")
	}
	if i := slices.Index(ids, v.Lead); i >= 0 {
		v.Pos, v.Total = i+1, len(ids)
		if i > 0 {
			v.Prev = ids[i-1]
		}
		if i+1 < len(ids) {
			v.Next = ids[i+1]
		}
	}
	copies, err := a.store.CopiesOf(p.ID)
	if err != nil {
		return err
	}
	if len(copies) > 0 {
		c, _ := bestCopy(copies)
		v.FileName = path.Base(c.Path)
		if dir := parent(c.Path); dir != "" {
			v.InFolder = &Crumb{path.Base(dir), Folder{Source: c.SourceID, Path: dir}.Link()}
		}
	}
	if v.Where, err = a.whereIs(p); err != nil {
		return err
	}
	return a.render(w, "viewer", v)
}

func (a *App) whereIs(p Photo) (Where, error) {
	wh := Where{PhotoID: p.ID, Kind: p.Kind, OnImmich: p.ImmichID != "" && a.immich.Config().On()}
	copies, err := a.store.CopiesOf(p.ID)
	if err != nil {
		return wh, err
	}
	sources, err := a.sourceMap()
	if err != nil {
		return wh, err
	}
	sticks, onPC, _ := a.homes(copies, sources)
	wh.OnPC = onPC
	for i := range sticks {
		switch {
		case i == 0 && a.lib.Here(sticks[i].ID):
			wh.Here = &sticks[i]
		case i == 0 && !onPC:
			wh.Get = &sticks[i]
		default:
			wh.Also = append(wh.Also, sticks[i])
		}
	}
	h := fnv.New32a()
	fmt.Fprint(h, wh.OnPC, wh.Here != nil, wh.OnImmich, sticks)
	wh.Version = fmt.Sprintf("%x", h.Sum32())
	return wh, nil
}

// where is polled by the open photo, so the card turns green the moment the
// right stick goes in.
func (a *App) where(w http.ResponseWriter, r *http.Request) error {
	p, err := a.store.Photo(id(r))
	if err != nil {
		return err
	}
	wh, err := a.whereIs(p)
	if err != nil {
		return err
	}
	if r.URL.Query().Get("v") == wh.Version {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return a.render(w, "where", wh)
}

func (a *App) fav(w http.ResponseWriter, r *http.Request) error {
	p, err := a.store.Photo(id(r))
	if err != nil {
		return err
	}
	p.Fav = !p.Fav
	if err := a.store.SetFav(p.ID, p.Fav); err != nil {
		return err
	}
	return a.render(w, "fav", p)
}

func (a *App) note(w http.ResponseWriter, r *http.Request) error {
	note := strings.TrimSpace(r.FormValue("note"))
	if len(note) > 4000 {
		note = strings.ToValidUTF8(note[:4000], "")
	}
	if err := a.store.SetNote(id(r), note); err != nil {
		return err
	}
	_, err := io.WriteString(w, "Saved")
	return err
}

func (a *App) date(w http.ResponseWriter, r *http.Request) error {
	var d Date
	var err error
	if r.FormValue("year") != "" {
		d, err = roughDate(r)
	} else {
		d.Time, err = time.ParseInLocation("2006-01-02", r.FormValue("date"), time.Local)
		d.Time = d.Add(12 * time.Hour)
	}
	if err != nil || !plausible(d.Time) {
		_, err := io.WriteString(w, "That date doesn’t look right.")
		return err
	}
	d.Rank = rankPerson
	if err := a.store.SetDate(id(r), d); err != nil {
		return err
	}
	p, err := a.store.Photo(id(r))
	if err != nil {
		return err
	}
	return a.render(w, "newdate", whenText(p))
}

func (a *App) find(p Photo) (string, error) {
	copies, err := a.store.CopiesOf(p.ID)
	if err != nil {
		return "", err
	}
	// Prefer the computer's own copy.
	slices.SortStableFunc(copies, func(x, y Copy) int {
		if (x.SourceID == a.lib.pcID) == (y.SourceID == a.lib.pcID) {
			return 0
		} else if x.SourceID == a.lib.pcID {
			return -1
		}
		return 1
	})
	return a.lib.Find(copies), nil
}

func (a *App) save(w http.ResponseWriter, r *http.Request) error {
	p, err := a.store.Photo(id(r))
	if err != nil {
		return err
	}
	from, err := a.find(p)
	if err != nil {
		return err
	}
	if from == "" && p.ImmichID != "" {
		if from, err = a.download(r.Context(), p); err != nil {
			log.Printf("immich download: %v", err)
			return a.render(w, "said", "I couldn’t get it from the family server just now.")
		}
		defer os.RemoveAll(filepath.Dir(from))
	}
	if from == "" {
		return a.render(w, "said", "I need its stick plugged in first.")
	}
	to, err := a.lib.SaveCopy(from)
	if err != nil {
		log.Printf("save: %v", err)
		return a.render(w, "said", "I couldn’t save it. The computer may be full.")
	}
	a.lib.LookAt(a.ctx, a.lib.pcID)
	return a.render(w, "said", "Saved in Pictures, in the folder “"+filepath.Base(filepath.Dir(to))+"”.")
}

// download fetches the original from Immich into a temporary folder.
func (a *App) download(ctx context.Context, p Photo) (string, error) {
	copies, err := a.store.CopiesOf(p.ID)
	if err != nil {
		return "", err
	}
	if len(copies) == 0 {
		return "", errors.New("no file name known")
	}
	res, err := a.immich.Fetch(ctx, p.ImmichID, "original", nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	dir, err := os.MkdirTemp("", "grandmas-photos-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, filepath.Base(filepath.FromSlash(copies[0].Path)))
	f, err := os.Create(path)
	if err == nil {
		_, err = io.Copy(f, res.Body)
		if e := f.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	if t, e := time.ParseInLocation("2006-01-02T15:04:05", p.Taken, time.Local); e == nil {
		os.Chtimes(path, t, t)
	}
	return path, nil
}

func (a *App) open(w http.ResponseWriter, r *http.Request) error {
	return a.withFile(w, r, openFile)
}
func (a *App) folder(w http.ResponseWriter, r *http.Request) error {
	return a.withFile(w, r, showInFolder)
}

func (a *App) withFile(w http.ResponseWriter, r *http.Request, do func(string) error) error {
	p, err := a.store.Photo(id(r))
	if err != nil {
		return err
	}
	file, err := a.find(p)
	if err != nil {
		return err
	}
	if file == "" {
		return a.render(w, "said", "I need its stick plugged in first.")
	}
	if err := do(file); err != nil {
		log.Printf("open: %v", err)
		return a.render(w, "said", "Windows couldn’t open it.")
	}
	return a.render(w, "said", "Opening…")
}

func (a *App) picture(w http.ResponseWriter, r *http.Request) error {
	hash := r.PathValue("hash")
	if raw, err := hex.DecodeString(hash); err != nil || len(raw) != 16 {
		http.NotFound(w, r)
		return nil
	}
	file := a.lib.thumbPath(hash)
	if _, err := os.Stat(file); err != nil {
		http.NotFound(w, r)
		return nil
	}
	// Pictures are sometimes redrawn, so the window asks each time if its copy
	// is still good. That is quick: the answer comes from this computer.
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, file)
	return nil
}

// full serves the original at its full size, from a stick, the computer or Immich.
func (a *App) full(w http.ResponseWriter, r *http.Request) error {
	p, err := a.store.Photo(id(r))
	if err != nil {
		http.NotFound(w, r)
		return nil
	}
	file, err := a.find(p)
	if err != nil {
		return err
	}
	if file == "" {
		what := "thumbnail?size=fullsize"
		if p.Kind == "video" {
			what = "video/playback"
		}
		res, err := a.immich.Fetch(r.Context(), p.ImmichID, what, r.Header)
		if err != nil {
			http.NotFound(w, r)
			return nil
		}
		defer res.Body.Close()
		for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
			if v := res.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		w.WriteHeader(res.StatusCode)
		io.Copy(w, res.Body)
		return nil
	}
	switch strings.ToLower(filepath.Ext(file)) {
	case ".heic", ".heif", ".tif", ".tiff":
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		m, turn := Media{}, 1
		readExif(data, &m, &turn)
		img, err := decode(data, looksHEIC(data))
		if err != nil {
			http.NotFound(w, r)
			return nil
		}
		w.Header().Set("Content-Type", "image/jpeg")
		return jpeg.Encode(w, upright(shrink(img, 6000), turn), &jpeg.Options{Quality: 90})
	case ".mov":
		// Browsers refuse "video/quicktime" even when they can play what's inside.
		w.Header().Set("Content-Type", "video/mp4")
	}
	http.ServeFile(w, r, file)
	return nil
}

// ---- what's happening ----

type Notice struct {
	Source
	New, Working bool
	Done         string
}

// lastSeen is when our window last checked in, proof that it's drawing.
var lastSeen atomic.Int64

func (a *App) status(w http.ResponseWriter, r *http.Request) error {
	lastSeen.Store(time.Now().Unix())
	sources, err := a.store.Sources()
	if err != nil {
		return err
	}
	var list []Notice
	moreNew := 0
	a.lib.mu.Lock()
	for _, s := range sources {
		_, here := a.lib.online[s.ID]
		job := a.lib.jobs[s.ID]
		n := Notice{Source: s, New: s.IsStick() && !s.Named && s.Number > 0, Working: job != nil, Done: a.lib.finished[s.ID].Text}
		// Good news needn't stay up all day if she leaves the stick in.
		if f := a.lib.finished[s.ID]; !f.Trouble && (time.Since(f.At) > 3*time.Minute || !f.News && (n.New || time.Since(f.At) > 15*time.Second)) {
			n.Done = ""
		}
		if n.New && here {
			if moreNew++; moreNew > 1 {
				continue // one introduction at a time
			}
		}
		if s.IsStick() && here && (n.New || n.Working || n.Done != "") || !s.IsStick() && job != nil && job.Total.Load() > 3 {
			list = append(list, n)
		}
	}
	a.lib.mu.Unlock()
	var b bytes.Buffer
	if err := a.views.ExecuteTemplate(&b, "notices", list); err != nil {
		return err
	}
	h := fnv.New32a()
	fmt.Fprint(h, a.lib.arrivals.Load(), b.String())
	version := fmt.Sprintf("%x", h.Sum32())
	if r.URL.Query().Get("v") == version {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return a.render(w, "status", map[string]any{"Version": version, "Arrivals": a.lib.arrivals.Load(), "HTML": template.HTML(b.String())})
}

func (a *App) progress(w http.ResponseWriter, r *http.Request) error {
	a.lib.mu.Lock()
	job := a.lib.jobs[id(r)]
	a.lib.mu.Unlock()
	if job == nil {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return a.render(w, "progress", map[string]any{"Done": int(job.Done.Load()), "Total": int(job.Total.Load())})
}

func (a *App) look(w http.ResponseWriter, r *http.Request) error {
	for _, s := range a.lib.Online() {
		a.lib.LookAt(a.ctx, s)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}

// ---- sticks ----

type StickCard struct {
	Source
	SourceStats
	Here bool
}

func (a *App) stickCards() ([]StickCard, error) {
	all, err := a.store.Sources()
	if err != nil {
		return nil, err
	}
	stats, err := a.store.StickStats(a.lib.pcID)
	if err != nil {
		return nil, err
	}
	var out []StickCard
	for _, s := range all {
		if !s.IsStick() || s.Number == 0 {
			continue
		}
		st := stats[s.ID]
		if st == nil {
			st = &SourceStats{}
		}
		c := StickCard{Source: s, SourceStats: *st, Here: a.lib.Here(s.ID)}
		out = append(out, c)
	}
	// Plugged-in sticks first, then by number.
	slices.SortStableFunc(out, func(x, y StickCard) int {
		if x.Here != y.Here {
			if x.Here {
				return -1
			}
			return 1
		}
		return x.Number - y.Number
	})
	return out, nil
}

func (a *App) sticks(w http.ResponseWriter, r *http.Request) error {
	cards, err := a.stickCards()
	if err != nil {
		return err
	}
	return a.page(w, "sticks", "My sticks", "sticks", "", cards)
}

func (a *App) labels(w http.ResponseWriter, r *http.Request) error {
	cards, err := a.stickCards()
	if err != nil {
		return err
	}
	slices.SortFunc(cards, func(x, y StickCard) int { return x.Number - y.Number })
	return a.page(w, "labels", "Stickers and list", "sticks", "", cards)
}

func (a *App) editStick(w http.ResponseWriter, r *http.Request) error {
	s, err := a.store.Source(id(r))
	if err != nil || !s.IsStick() {
		http.Redirect(w, r, "/sticks", http.StatusSeeOther)
		return nil
	}
	if !s.Named && s.Name == "" && !dullLabel(s.Label) {
		s.Name = s.Label
	}
	return a.page(w, "editstick", s.Title(), "naming", "", s)
}

// dullLabel spots the names sticks come with, which help nobody.
func dullLabel(l string) bool {
	l = strings.ToLower(l)
	for _, w := range []string{"usb", "sandisk", "kingston", "lexar", "pny", "no name", "untitled", "new volume", "removable", "cruzer", "transcend", "toshiba", "samsung", "verbatim", "store n go", "disk", "drive", "volume"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return len(l) < 3
}

func (a *App) saveStick(w http.ResponseWriter, r *http.Request) error {
	clip := func(k string) string {
		v := []rune(strings.TrimSpace(r.FormValue(k)))
		return string(v[:min(len(v), 80)])
	}
	colour := r.FormValue("color")
	if !slices.Contains(stickColours, colour) {
		colour = "silver"
	}
	if err := a.store.NameSource(id(r), clip("name"), colour, clip("kept")); err != nil {
		return err
	}
	http.Redirect(w, r, "/sticks", http.StatusSeeOther)
	return nil
}

func (a *App) forgetStick(w http.ResponseWriter, r *http.Request) error {
	s, err := a.store.Source(id(r))
	if err != nil {
		return err
	}
	if s.IsStick() && a.lib.Root(s.ID) == "" {
		if err := a.store.ForgetSource(s.ID); err != nil {
			return err
		}
	}
	http.Redirect(w, r, "/sticks", http.StatusSeeOther)
	return nil
}

// ---- settings ----

func (a *App) settings(w http.ResponseWriter, r *http.Request) error { return a.showSettings(w, "") }

func (a *App) showSettings(w http.ResponseWriter, trouble string) error {
	return a.page(w, "settings", "Settings", "settings", "", map[string]any{
		"Folders": strings.Join(a.lib.folders(), "\n"), "Words": a.store.Setting("private_words", privateWords), "LeftOut": a.store.Setting("left_out", ""), "Text": a.store.Setting("text", ""), "Stack": a.store.Setting("stack", "1") == "1", "Dir": a.store.dir, "Version": version,
		"Immich": a.immich.Status(), "Trouble": trouble, "Permissions": strings.Join(immichPermissions, ", "),
	})
}

func (a *App) saveSettings(w http.ResponseWriter, r *http.Request) error {
	if err := a.store.SetSetting("text", r.FormValue("text")); err != nil {
		return err
	}
	stack := "0"
	if r.FormValue("stack") != "" {
		stack = "1"
	}
	if err := a.store.SetSetting("stack", stack); err != nil {
		return err
	}
	var folders []string
	for _, f := range strings.Split(r.FormValue("folders"), "\n") {
		if f = strings.Trim(strings.TrimSpace(f), `"`); f != "" && filepath.IsAbs(f) {
			folders = append(folders, filepath.Clean(f))
		}
	}
	if len(folders) == 0 {
		pictures, _, _ := homeFolders()
		folders = []string{pictures}
	}
	if err := a.store.SetSetting("folders", strings.Join(folders, "\n")); err != nil {
		return err
	}
	for key, field := range map[string]string{"private_words": "words", "left_out": "leftout"} {
		if err := a.store.SetSetting(key, strings.TrimSpace(strings.ReplaceAll(r.FormValue(field), "\r", ""))); err != nil {
			return err
		}
	}
	if err := a.lib.forgetLeftOut(); err != nil {
		return err
	}
	for _, s := range a.lib.Online() {
		a.lib.LookAt(a.ctx, s)
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
	return nil
}

func (a *App) saveImmich(w http.ResponseWriter, r *http.Request) error {
	kbps, _ := strconv.Atoi(r.FormValue("speed"))
	c := immichConfig{URL: r.FormValue("url"), Key: strings.TrimSpace(r.FormValue("key")), Send: r.FormValue("send") != "", KBps: max(0, kbps)}
	if err := a.immich.Save(r.Context(), c); err != nil {
		var said sayable
		if errors.As(err, &said) {
			return a.showSettings(w, string(said))
		}
		return err
	}
	http.Redirect(w, r, "/settings#immich", http.StatusSeeOther)
	return nil
}

func (a *App) immichOff(w http.ResponseWriter, r *http.Request) error {
	if err := a.immich.Forget(); err != nil {
		return err
	}
	http.Redirect(w, r, "/settings#immich", http.StatusSeeOther)
	return nil
}

func (a *App) immichStatus(w http.ResponseWriter, r *http.Request) error {
	return a.render(w, "immichstatus", a.immich.Status())
}

// ---- words and pictures ----

func parseTaken(p Photo) time.Time {
	t, _ := time.ParseInLocation("2006-01-02T15:04:05", p.Taken, time.Local)
	return t
}

// whenText is honest about how sure we are.
func whenText(p Photo) string {
	t := parseTaken(p)
	switch d := p.Date(); {
	case d.Unsure():
		return "Not sure when"
	case d.MonthOnly:
		return t.Format("January 2006")
	case p.MD == 0:
		return "Around " + t.Format("2006")
	case p.DateRank >= rankName:
		return t.Format("Monday, January 2, 2006")
	default:
		return "Probably " + t.Format("January 2006")
	}
}

func monthText(p Photo) string {
	if p.Date().Unsure() {
		return "Not sure when"
	}
	if p.MD == 0 {
		return "Around " + fmt.Sprint(p.Year)
	}
	return parseTaken(p).Format("January 2006")
}

func ago(s string) string {
	t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local)
	if err != nil {
		return "never"
	}
	n := time.Now()
	days := int(time.Date(n.Year(), n.Month(), n.Day(), 12, 0, 0, 0, time.UTC).Sub(time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, time.UTC)).Hours() / 24)
	switch {
	case days <= 0:
		return "today"
	case days == 1:
		return "yesterday"
	case days < 14:
		return fmt.Sprintf("%d days ago", days)
	default:
		return t.Format("January 2, 2006")
	}
}

var paint = map[string][2]string{ // body, lettering
	"red": {"#c4302b", "#fff"}, "blue": {"#1f62b8", "#fff"}, "green": {"#2c7d3a", "#fff"}, "yellow": {"#f4c62f", "#14211e"},
	"purple": {"#7a3fa0", "#fff"}, "orange": {"#ee8432", "#14211e"}, "pink": {"#ec8fb6", "#14211e"}, "black": {"#2a2d2f", "#fff"},
	"white": {"#ffffff", "#14211e"}, "silver": {"#b9c2c5", "#14211e"},
}

// stickPicture draws the actual stick to look for: its color and its number.
func stickPicture(colour string, number int) template.HTML {
	c, ok := paint[colour]
	if !ok {
		c = paint["silver"]
	}
	return template.HTML(fmt.Sprintf(`<svg class="stick" viewBox="0 0 124 56" role="img" aria-label="%s stick, number %d">`+
		`<rect x="84" y="13" width="37" height="30" rx="2" fill="#dfe5e6" stroke="#5c6a66" stroke-width="2"/>`+
		`<rect x="101" y="19" width="7" height="6" fill="#5c6a66"/><rect x="101" y="31" width="7" height="6" fill="#5c6a66"/>`+
		`<rect x="2" y="3" width="86" height="50" rx="11" fill="%s" stroke="#14211e" stroke-opacity=".45" stroke-width="2"/>`+
		`<circle cx="15" cy="28" r="5" fill="#fff" stroke="#14211e" stroke-opacity=".45" stroke-width="2"/>`+
		`<text x="54" y="40" text-anchor="middle" font-size="35" font-weight="800" fill="%s">%d</text></svg>`,
		template.HTMLEscapeString(colour), number, c[0], c[1], number))
}
