package main

import (
	"database/sql"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "turso.tech/database/tursogo"
)

// Store is the catalogue: every stick ever seen, every photo, and where each
// copy of that photo lives. It never touches the photos themselves.
type Store struct {
	db      *sql.DB
	dir     string
	version atomic.Int64 // bumped when photos change, so remembered answers refresh
	added   atomic.Int64 // bumped for each file read, which can wait a little
	shelf   remembered[[]YearCount]
	onStick remembered[map[int64]*SourceStats]
	words   remembered[map[string]int]
}

// migrations are applied in order and tracked with PRAGMA user_version.
// Never edit one that has shipped; add another.
var migrations = []string{`
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE sources (
	id INTEGER PRIMARY KEY,
	kind TEXT NOT NULL,                  -- 'computer' or 'stick'
	key TEXT NOT NULL UNIQUE,            -- volume serial + size for sticks
	number INTEGER NOT NULL DEFAULT 0,   -- the number written on the sticker
	name TEXT NOT NULL DEFAULT '',
	colour TEXT NOT NULL DEFAULT 'silver',
	kept_in TEXT NOT NULL DEFAULT '',
	label TEXT NOT NULL DEFAULT '',      -- the name Windows shows
	named INTEGER NOT NULL DEFAULT 0,    -- has someone filled in the form?
	last_seen TEXT NOT NULL DEFAULT '',
	last_scan TEXT NOT NULL DEFAULT ''
);
CREATE TABLE photos (
	id INTEGER PRIMARY KEY,
	hash TEXT NOT NULL UNIQUE,
	kind TEXT NOT NULL,                  -- 'photo' or 'video'
	taken TEXT NOT NULL,                 -- local time, 2006-01-02T15:04:05
	date_rank INTEGER NOT NULL,          -- how sure we are, see dates.go
	year INTEGER NOT NULL,
	md INTEGER NOT NULL,                 -- month*100 + day; 0 when only the year is known
	w INTEGER NOT NULL DEFAULT 0,
	h INTEGER NOT NULL DEFAULT 0,
	ok INTEGER NOT NULL DEFAULT 0,       -- 1 when a preview was made
	place TEXT NOT NULL DEFAULT '',
	note TEXT NOT NULL DEFAULT '',
	fav INTEGER NOT NULL DEFAULT 0,
	copies INTEGER NOT NULL DEFAULT 0,
	immich_id TEXT NOT NULL DEFAULT '',  -- set once Immich has it
	send_tries INTEGER NOT NULL DEFAULT 0,
	send_error TEXT NOT NULL DEFAULT '',
	people TEXT NOT NULL DEFAULT '',     -- names from Immich, 'Emma, Jack'
	words TEXT NOT NULL DEFAULT ''       -- ' lower case words ' for searching
);
CREATE INDEX photos_taken ON photos(taken);
CREATE INDEX photos_immich ON photos(immich_id);
CREATE TABLE copies (
	id INTEGER PRIMARY KEY,
	photo_id INTEGER NOT NULL,
	source_id INTEGER NOT NULL,
	path TEXT NOT NULL,                  -- relative to the stick; absolute on the computer
	size INTEGER NOT NULL,
	mtime INTEGER NOT NULL
);
CREATE UNIQUE INDEX copies_where ON copies(source_id, path);
CREATE INDEX copies_photo ON copies(photo_id);
`, `
-- Version 1 drew iPhone photos in the wrong colors. Read them again.
UPDATE copies SET mtime=0 WHERE LOWER(path) LIKE '%.heic' OR LOWER(path) LIKE '%.heif';
`, `
-- A fingerprint of how each photo looks, to stack shots that are nearly the same.
ALTER TABLE photos ADD COLUMN look INTEGER NOT NULL DEFAULT 0;
-- Year 0 is the "Not sure when" shelf: all we have is the file's own date.
UPDATE photos SET year=0, md=0 WHERE date_rank<=1;
-- Videos say when they were filmed, which we never looked at before.
UPDATE copies SET mtime=0 WHERE photo_id IN (SELECT id FROM photos WHERE kind='video' AND date_rank<=1);
`}

// remembered keeps the answer to a question that means going through every
// photo. While sticks are being read, photos arrive many times a second, so
// then an answer is used for a while before asking again.
type remembered[T any] struct {
	mu             sync.Mutex
	known          bool
	value          T
	version, added int64
	at             time.Time
	took           time.Duration
}

func (r *remembered[T]) get(s *Store, ask func() (T, error)) (T, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	version, added := s.version.Load(), s.added.Load()
	if r.known && r.version == version && (r.added == added || time.Since(r.at) < max(10*time.Second, 30*r.took)) {
		return r.value, nil
	}
	start := time.Now()
	v, err := ask()
	if err != nil {
		return v, err
	}
	r.known, r.value, r.version, r.added, r.at, r.took = true, v, version, added, time.Now(), time.Since(start)
	return v, nil
}

type Source struct {
	ID                                              int64
	Kind, Key                                       string
	Number                                          int
	Name, Colour, KeptIn, Label, LastSeen, LastScan string
	Named                                           bool
}

func (s Source) IsStick() bool { return s.Kind == "stick" }

// Title is what we call it on screen: "Stick 3" or "This computer".
func (s Source) Title() string {
	if s.IsStick() && s.Number == 0 {
		return "this stick"
	} else if s.IsStick() {
		return fmt.Sprintf("Stick %d", s.Number)
	}
	return "This computer"
}

type Photo struct {
	ID                 int64
	Hash, Kind, Taken  string
	DateRank, Year, MD int
	W, H               int
	OK                 bool
	Place, Note        string
	Fav                bool
	Words              string
	ImmichID, People   string
}

func (p Photo) Date() Date {
	d := Date{Time: parseTaken(p), Rank: p.DateRank}
	d.YearOnly = p.MD == 0 && !d.Unsure()
	d.MonthOnly = p.MD > 0 && p.MD%100 == 0
	return d
}

type Copy struct {
	ID, PhotoID, SourceID int64
	Path                  string
	Size, Mtime           int64
}

// OpenStore opens the catalogue, first putting aside a daily backup. If the
// catalogue cannot be opened it falls back to the newest backup that can,
// because the names and notes in it can't be recreated by scanning.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "photos.db")
	s, err := openAt(dir, path)
	if err == nil {
		if err := s.backup(); err != nil {
			log.Printf("backup: %v", err)
		}
		if err := s.redate(); err != nil {
			log.Printf("redate: %v", err)
		}
		return s, nil
	}
	if _, statErr := os.Stat(path); statErr != nil {
		return nil, err
	}
	log.Printf("catalogue would not open: %v", err)
	backups, _ := filepath.Glob(filepath.Join(dir, "backups", "photos-*.db"))
	sort.Sort(sort.Reverse(sort.StringSlice(backups)))
	aside := path + ".damaged-" + time.Now().Format("20060102-150405")
	for _, f := range []string{"", "-wal", "-shm"} {
		if e := os.Rename(path+f, aside+f); e != nil && !os.IsNotExist(e) {
			return nil, fmt.Errorf("%w (and could not set it aside: %v)", err, e)
		}
	}
	for _, b := range backups {
		if copyFile(b, path) != nil {
			continue
		}
		if s, e := openAt(dir, path); e == nil {
			log.Printf("restored %s", b)
			return s, nil
		}
		os.Remove(path)
		os.Remove(path + "-wal")
	}
	return openAt(dir, path)
}

func openAt(dir, path string) (s *Store, err error) {
	// The driver panics if its native library can't be loaded.
	defer func() {
		if r := recover(); r != nil {
			s, err = nil, fmt.Errorf("database engine: %v", r)
		}
	}()
	db, err := sql.Open("turso", path)
	if err != nil {
		return nil, err
	}
	// One connection: every statement here is short, and this rules out
	// lock contention between the scanner and the window.
	db.SetMaxOpenConns(1)
	s = &Store{db: db, dir: dir}
	if err = s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	var have int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&have); err != nil {
		return err
	}
	if have > len(migrations) {
		return fmt.Errorf("this catalogue was made by a newer version of the app")
	}
	if have > 0 && have < len(migrations) {
		// If an update has to be undone, the old version needs its own catalogue.
		if err := s.backupTo("photos-" + time.Now().Format("2006-01-02-150405") + ".db"); err != nil {
			return err
		}
	}
	for i := have; i < len(migrations); i++ {
		err := s.tx(func(tx *sql.Tx) error {
			for _, stmt := range splitSQL(migrations[i]) {
				if _, err := tx.Exec(stmt); err != nil {
					return fmt.Errorf("%w in %q", err, stmt)
				}
			}
			_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", i+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	// Touch every table so damage is noticed now, while we can still restore.
	for _, t := range []string{"settings", "sources", "photos", "copies"} {
		var n int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM " + t).Scan(&n); err != nil {
			return err
		}
	}
	return nil
}

func splitSQL(script string) []string {
	var clean strings.Builder
	for _, line := range strings.Split(script, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		clean.WriteString(line + "\n")
	}
	var out []string
	for _, stmt := range strings.Split(clean.String(), ";") {
		if strings.TrimSpace(stmt) != "" {
			out = append(out, strings.TrimSpace(stmt))
		}
	}
	return out
}

// backup keeps one copy per day, for up to the last seven days the app was used.
func (s *Store) backup() error {
	return s.backupTo("photos-" + time.Now().Format("2006-01-02") + ".db")
}

func (s *Store) backupTo(name string) error {
	dir := filepath.Join(s.dir, "backups")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	dest := filepath.Join(dir, name)
	if _, err := os.Stat(dest); err == nil {
		return nil
	}
	// Fold the write-ahead log into the main file so one file is the whole story.
	rows, err := s.db.Query("PRAGMA wal_checkpoint(TRUNCATE)")
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(s.dir, "photos.db"), dest); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "photos-*.db"))
	sort.Strings(old)
	// A big catalogue gets fewer, so they don't fill the computer.
	keep := 7
	if info, err := os.Stat(dest); err == nil && info.Size() > 0 {
		keep = int(max(2, min(7, (100<<20)/info.Size())))
	}
	for len(old) > keep {
		os.Remove(old[0])
		old = old[1:]
	}
	return nil
}

// copyFile writes to a temporary name first, so a half-finished copy never
// looks like a real one, and keeps the original's date.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := to + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, in)
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil && n != info.Size() {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		os.Chtimes(tmp, info.ModTime(), info.ModTime())
		err = os.Rename(tmp, to)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func (s *Store) Close() { s.db.Close() }

func (s *Store) tx(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) Setting(key, def string) string {
	var v string
	if s.db.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&v) != nil {
		return def
	}
	return v
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, value)
	return err
}

// ---- sources ----

const sourceCols = "id,kind,key,number,name,colour,kept_in,label,named,last_seen,last_scan"

func (s *Store) Sources() ([]Source, error) {
	rows, err := s.db.Query("SELECT " + sourceCols + " FROM sources ORDER BY kind, number")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		var x Source
		if err := rows.Scan(&x.ID, &x.Kind, &x.Key, &x.Number, &x.Name, &x.Colour, &x.KeptIn, &x.Label, &x.Named, &x.LastSeen, &x.LastScan); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) Source(id int64) (Source, error) {
	all, err := s.Sources()
	if err != nil {
		return Source{}, err
	}
	for _, x := range all {
		if x.ID == id {
			return x, nil
		}
	}
	return Source{}, sql.ErrNoRows
}

var stickColours = []string{"red", "blue", "green", "yellow", "purple", "orange", "pink", "black", "white", "silver"}

// EnsureSource finds the stick with this key, or starts a record for a new one.
func (s *Store) EnsureSource(kind, key, label string) (Source, error) {
	all, err := s.Sources()
	if err != nil {
		return Source{}, err
	}
	for _, x := range all {
		if x.Key == key {
			_, err := s.db.Exec("UPDATE sources SET last_seen=?, label=? WHERE id=?", now(), label, x.ID)
			return x, err
		}
	}
	if _, err := s.db.Exec("INSERT INTO sources(kind,key,label,last_seen) VALUES(?,?,?,?)", kind, key, label, now()); err != nil {
		return Source{}, err
	}
	var id int64
	if err := s.db.QueryRow("SELECT id FROM sources WHERE key=?", key).Scan(&id); err != nil {
		return Source{}, err
	}
	return s.Source(id)
}

// NumberStick gives a stick the next number, once it turns out to have photos.
// Numbers are never reused: an old sticker must not point at a new stick.
func (s *Store) NumberStick(id int64) error {
	return s.tx(func(tx *sql.Tx) error {
		var have, last int
		if err := tx.QueryRow("SELECT number FROM sources WHERE id=? AND kind='stick'", id).Scan(&have); err != nil || have > 0 {
			if err == sql.ErrNoRows {
				return nil // the computer
			}
			return err
		}
		if err := tx.QueryRow("SELECT CAST(value AS INTEGER) FROM settings WHERE key='last_stick_number'").Scan(&last); err != nil && err != sql.ErrNoRows {
			return err
		}
		if _, err := tx.Exec("INSERT INTO settings(key,value) VALUES('last_stick_number',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", fmt.Sprint(last+1)); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE sources SET number=? WHERE id=?", last+1, id)
		return err
	})
}

func (s *Store) NameSource(id int64, name, colour, keptIn string) error {
	defer s.version.Add(1) // its name can be searched for
	_, err := s.db.Exec("UPDATE sources SET name=?, colour=?, kept_in=?, named=1 WHERE id=?", name, colour, keptIn, id)
	return err
}

// ForgetSource drops a stick she no longer owns from the catalogue.
func (s *Store) ForgetSource(id int64) error {
	defer s.version.Add(1)
	return s.tx(func(tx *sql.Tx) error {
		for _, q := range []string{
			"UPDATE photos SET copies = copies - (SELECT COUNT(*) FROM copies c WHERE c.photo_id=photos.id AND c.source_id=?) WHERE id IN (SELECT photo_id FROM copies WHERE source_id=?)",
		} {
			if _, err := tx.Exec(q, id, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("DELETE FROM copies WHERE source_id=?", id); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM sources WHERE id=?", id)
		return err
	})
}

type SourceStats struct {
	Photos, Videos int
	From, To       int
	Covers         []string
}

// StickStats describes what's on every source, by its id.
func (s *Store) StickStats(pc int64) (map[int64]*SourceStats, error) {
	return s.onStick.get(s, func() (map[int64]*SourceStats, error) {
		type cover struct {
			fav  bool
			year int
			hash string
		}
		out, covers := map[int64]*SourceStats{}, map[int64][]cover{}
		var last int64
		var on []int64 // where the photo in hand is
		err := s.everyCopy("1=1", func(f []string) {
			photo, source, video, ok := atoi(f[0]), atoi(f[1]), f[2] == "video", f[4] == "1"
			c := cover{f[5] == "1", int(atoi(f[3])), f[6]}
			if photo != last {
				on, last = on[:0], photo
			}
			if slices.Contains(on, source) {
				return // twice on the same stick
			}
			on = append(on, source)
			st := out[source]
			if st == nil {
				st = &SourceStats{From: c.year, To: c.year}
				out[source] = st
			}
			if c.year > 0 && (st.From == 0 || c.year < st.From) {
				st.From = c.year
			}
			st.To = max(st.To, c.year)
			if video {
				st.Videos++
			} else {
				st.Photos++
			}
			if ok && source != pc {
				covers[source] = append(covers[source], c)
			}
		}, "c.photo_id", "c.source_id", "p.kind", "p.year", "p.ok", "p.fav", "p.hash")
		if err != nil {
			return nil, err
		}
		// Evenly spaced covers give a fair idea of what's on the stick.
		const want = 4
		for source, list := range covers {
			slices.SortStableFunc(list, func(a, b cover) int {
				if a.fav != b.fav {
					if a.fav {
						return -1
					}
					return 1
				}
				return a.year - b.year
			})
			for i := 0; i < want && i < len(list); i++ {
				j := i
				if len(list) > want {
					j = i * len(list) / want
				}
				out[source].Covers = append(out[source].Covers, list[j].hash)
			}
		}
		return out, nil
	})
}

// Fetching rows one by one from the database is slow once there are hundreds of
// thousands. These have it join them into long strings, which is far quicker.
const (
	rowSep   = "\x1e"
	fieldSep = "\x1f"
)

// everyCopy goes through all copies with their photos, a block at a time and in
// order of photo. fields are SQL expressions that are never NULL.
func (s *Store) everyCopy(where string, fn func(f []string), fields ...string) error {
	var last int64
	if err := s.db.QueryRow("SELECT COALESCE(MAX(id),0) FROM photos").Scan(&last); err != nil {
		return err
	}
	q := "SELECT group_concat(r, char(30)) FROM (SELECT " + strings.Join(fields, "||char(31)||") +
		" AS r FROM copies c JOIN photos p ON p.id=c.photo_id WHERE c.photo_id>? AND c.photo_id<=? AND " + where + " ORDER BY c.photo_id)"
	const block = 20000
	for from := int64(0); from < last; from += block {
		var rows sql.NullString
		if err := s.db.QueryRow(q, from, from+block).Scan(&rows); err != nil {
			return err
		}
		if rows.String == "" {
			continue
		}
		for r := range strings.SplitSeq(rows.String, rowSep) {
			fn(strings.Split(r, fieldSep))
		}
	}
	return nil
}

func atoi(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
func itoa(n int) string   { return strconv.Itoa(n) }

func (s *Store) strings(q string, args ...any) ([]string, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) ints(q string, args ...any) ([]int64, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---- photos ----

const photoCols = "id,hash,kind,taken,date_rank,year,md,w,h,ok,place,note,fav,words,immich_id,people"

func scanPhoto(r interface{ Scan(...any) error }) (p Photo, err error) {
	err = r.Scan(&p.ID, &p.Hash, &p.Kind, &p.Taken, &p.DateRank, &p.Year, &p.MD, &p.W, &p.H, &p.OK, &p.Place, &p.Note, &p.Fav, &p.Words, &p.ImmichID, &p.People)
	return
}

func (s *Store) Photo(id int64) (Photo, error) {
	return scanPhoto(s.db.QueryRow("SELECT "+photoCols+" FROM photos WHERE id=?", id))
}

// Photos returns the given photos in the order asked for.
func (s *Store) Photos(ids []int64) ([]Photo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query("SELECT " + photoCols + " FROM photos WHERE id IN (" + joinIDs(ids) + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[int64]Photo{}
	for rows.Next() {
		p, err := scanPhoto(rows)
		if err != nil {
			return nil, err
		}
		byID[p.ID] = p
	}
	out := make([]Photo, 0, len(ids))
	for _, id := range ids {
		if p, ok := byID[id]; ok {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

func joinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return strings.Join(parts, ",")
}

func (s *Store) copyRows(where string, args ...any) ([]Copy, error) {
	rows, err := s.db.Query("SELECT id,photo_id,source_id,path,size,mtime FROM copies WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Copy
	for rows.Next() {
		var c Copy
		if err := rows.Scan(&c.ID, &c.PhotoID, &c.SourceID, &c.Path, &c.Size, &c.Mtime); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CopiesOf(photoID int64) ([]Copy, error) {
	return s.copyRows("photo_id=? ORDER BY id", photoID)
}

func (s *Store) CopiesFor(photoIDs []int64) (map[int64][]Copy, error) {
	out := map[int64][]Copy{}
	if len(photoIDs) == 0 {
		return out, nil
	}
	all, err := s.copyRows("photo_id IN (" + joinIDs(photoIDs) + ")")
	for _, c := range all {
		out[c.PhotoID] = append(out[c.PhotoID], c)
	}
	return out, err
}

// Found is one file the scanner has read.
type Found struct {
	Hash, Kind string
	Date       Date
	Look       int64
	Scanned    time.Time // the scanner's own date, if a scanner made it
	W, H       int
	OK         bool
	Place      string
	Caption    string
	Path       string // how the copy is stored
	SearchPath string // the folders and file name worth searching
	Size       int64
	Mtime      int64
}

// AddCopy records a file, joining it to the same photo elsewhere if we have it.
func (s *Store) AddCopy(sourceID int64, f Found) error {
	defer s.added.Add(1)
	return s.tx(func(tx *sql.Tx) error {
		p, err := scanPhoto(tx.QueryRow("SELECT "+photoCols+" FROM photos WHERE hash=?", f.Hash))
		if err == sql.ErrNoRows {
			_, err = tx.Exec("INSERT INTO photos(hash,kind,taken,date_rank,year,md,w,h,ok,place,note,look,words) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)",
				f.Hash, f.Kind, f.Date.Taken(), f.Date.Rank, f.Date.OnShelf(), f.Date.MD(), f.W, f.H, f.OK, f.Place, f.Caption, f.Look,
				addWords("", f.Place, f.Caption, f.SearchPath))
			if err != nil {
				return err
			}
			if err = tx.QueryRow("SELECT id FROM photos WHERE hash=?", f.Hash).Scan(&p.ID); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else {
			words := addWords(p.Words, f.SearchPath)
			if words != p.Words || (f.OK && !p.OK) {
				if _, err = tx.Exec("UPDATE photos SET words=?, ok=MAX(ok,?) WHERE id=?", words, f.OK, p.ID); err != nil {
					return err
				}
			}
			// Before version 3 a scanner's date passed for the camera's.
			was := p.Date()
			if was.Rank == rankCamera && !f.Scanned.IsZero() && f.Scanned.Equal(was.Time) {
				was.Rank = -1
			}
			if better(f.Date, was) {
				if _, err = tx.Exec("UPDATE photos SET taken=?, date_rank=?, year=?, md=? WHERE id=?", f.Date.Taken(), f.Date.Rank, f.Date.OnShelf(), f.Date.MD(), p.ID); err != nil {
					return err
				}
			}
		}
		var was int64
		err = tx.QueryRow("SELECT photo_id FROM copies WHERE source_id=? AND path=?", sourceID, f.Path).Scan(&was)
		switch {
		case err == sql.ErrNoRows:
			_, err = tx.Exec("INSERT INTO copies(photo_id,source_id,path,size,mtime) VALUES(?,?,?,?,?)", p.ID, sourceID, f.Path, f.Size, f.Mtime)
		case err == nil:
			_, err = tx.Exec("UPDATE copies SET photo_id=?, size=?, mtime=? WHERE source_id=? AND path=?", p.ID, f.Size, f.Mtime, sourceID, f.Path)
			if err == nil && was != p.ID {
				err = recount(tx, was)
			}
		}
		if err != nil {
			return err
		}
		return recount(tx, p.ID)
	})
}

func recount(tx *sql.Tx, photoID int64) error {
	_, err := tx.Exec("UPDATE photos SET copies=(SELECT COUNT(*) FROM copies WHERE photo_id=?) WHERE id=?", photoID, photoID)
	return err
}

// RemoveCopies forgets files that are no longer there. The photo row stays, so
// a note survives the file being moved somewhere else.
func (s *Store) RemoveCopies(gone []Copy) error {
	defer s.version.Add(1)
	return s.tx(func(tx *sql.Tx) error {
		for _, c := range gone {
			if _, err := tx.Exec("DELETE FROM copies WHERE id=?", c.ID); err != nil {
				return err
			}
			if err := recount(tx, c.PhotoID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SetFav(id int64, fav bool) error {
	_, err := s.db.Exec("UPDATE photos SET fav=? WHERE id=?", fav, id)
	return err
}

func (s *Store) SetNote(id int64, note string) error {
	return s.reword(id, func(p *Photo) { p.Note = note })
}

// reword changes the text on a photo and rebuilds its searchable words.
func (s *Store) reword(id int64, change func(*Photo)) error {
	p, err := s.Photo(id)
	if err != nil {
		return err
	}
	copies, err := s.CopiesOf(id)
	if err != nil {
		return err
	}
	change(&p)
	parts := []string{p.Place, p.Note, p.People}
	for _, c := range copies {
		parts = append(parts, searchPath(c.Path))
	}
	defer s.version.Add(1)
	_, err = s.db.Exec("UPDATE photos SET note=?, people=?, words=? WHERE id=?", p.Note, p.People, addWords("", parts...), id)
	return err
}

func (s *Store) SetDate(id int64, d Date) error {
	defer s.version.Add(1)
	_, err := s.db.Exec("UPDATE photos SET taken=?, date_rank=?, year=?, md=? WHERE id=?", d.Taken(), d.Rank, d.OnShelf(), d.MD(), id)
	return err
}

// datesVersion goes up when guessDate gets cleverer, so that photos we already
// know get the benefit too, without anyone plugging their sticks in again.
const datesVersion = "3"

func (s *Store) redate() error {
	if s.Setting("dates", "") == datesVersion {
		return nil
	}
	rows, err := s.db.Query("SELECT " + photoCols + " FROM photos WHERE copies>0 AND date_rank<=" + fmt.Sprint(rankCamera))
	if err != nil {
		return err
	}
	defer rows.Close()
	var photos []Photo
	for rows.Next() {
		p, err := scanPhoto(rows)
		if err != nil {
			return err
		}
		photos = append(photos, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	copies, err := s.copyRows("1=1")
	if err != nil {
		return err
	}
	where := map[int64][]Copy{}
	for _, c := range copies {
		where[c.PhotoID] = append(where[c.PhotoID], c)
	}
	changed := map[int64]Date{}
	var reread []int64
	for _, p := range photos {
		was := p.Date()
		if was.Rank == rankCamera {
			// A name saying it's older than that suggests a scan. Look again
			// when we can; if a real camera took it, nothing will change.
			for _, c := range where[p.ID] {
				if g := guessDate(c.Path); g.year > 0 && g.last < was.Year() {
					reread = append(reread, c.ID)
				}
			}
			continue
		}
		var edited time.Time
		if was.Rank == rankEdited {
			edited = was.Time
		}
		best := Date{Rank: -1}
		for _, c := range where[p.ID] {
			var mtime time.Time
			if c.Mtime > 0 { // 0 means we're waiting to read it again
				mtime = time.Unix(c.Mtime, 0)
			}
			if d := bestDate(time.Time{}, edited, c.Path, mtime); d.Rank >= rankFolder && better(d, best) {
				best = d
			}
		}
		if best.Rank >= was.Rank && (best.Taken() != was.Taken() || best.Rank != was.Rank || best.YearOnly != was.YearOnly) {
			changed[p.ID] = best
		}
	}
	defer s.version.Add(1)
	err = s.tx(func(tx *sql.Tx) error {
		for id, d := range changed {
			if _, err := tx.Exec("UPDATE photos SET taken=?, date_rank=?, year=?, md=? WHERE id=?", d.Taken(), d.Rank, d.OnShelf(), d.MD(), id); err != nil {
				return err
			}
		}
		for _, id := range reread {
			if _, err := tx.Exec("UPDATE copies SET mtime=0 WHERE id=?", id); err != nil {
				return err
			}
		}
		_, err := tx.Exec("INSERT INTO settings(key,value) VALUES('dates',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", datesVersion)
		return err
	})
	if err == nil {
		log.Printf("dates: %d of %d corrected from their names, %d to look at again", len(changed), len(photos), len(reread))
	}
	return err
}

type YearCount struct {
	Year, Count int
	Covers      []string
}

// YearShelf counts each year's photos and picks a few covers, favorites first.
// Year 0, at the end, is the ones we're not sure about.
func (s *Store) YearShelf() ([]YearCount, error) {
	return s.shelf.get(s, func() ([]YearCount, error) {
		rows, err := s.db.Query(`SELECT year, COUNT(*),
			MIN(CASE WHEN ok AND fav THEN id END), MAX(CASE WHEN ok AND fav THEN id END),
			MIN(CASE WHEN ok AND kind='photo' THEN id END), MAX(CASE WHEN ok AND kind='photo' THEN id END),
			MIN(CASE WHEN ok AND kind='photo' AND id%3=1 THEN id END), MIN(CASE WHEN ok AND kind='photo' AND id%3=2 THEN id END),
			MIN(CASE WHEN ok THEN id END), MAX(CASE WHEN ok THEN id END)
			FROM photos WHERE copies>0 GROUP BY year ORDER BY year DESC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []YearCount
		var covers [][]int64
		for rows.Next() {
			var y YearCount
			var c [8]sql.NullInt64
			if err := rows.Scan(&y.Year, &y.Count, &c[0], &c[1], &c[2], &c[3], &c[4], &c[5], &c[6], &c[7]); err != nil {
				return nil, err
			}
			var ids []int64
			for _, id := range c {
				if id.Valid && len(ids) < 3 && !slices.Contains(ids, id.Int64) {
					ids = append(ids, id.Int64)
				}
			}
			out, covers = append(out, y), append(covers, ids)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		for i, ids := range covers {
			for _, id := range ids {
				p, err := s.Photo(id)
				if err != nil {
					return nil, err
				}
				out[i].Covers = append(out[i].Covers, p.Hash)
			}
		}
		return out, nil
	})
}

// Months lists the months of a year that have photos, 1 to 12.
func (s *Store) Months(year int) ([]int64, error) {
	return s.ints("SELECT DISTINCT md/100 FROM photos WHERE copies>0 AND year=? AND md>0 ORDER BY 1", year)
}

func now() string { return time.Now().Format("2006-01-02T15:04:05") }
