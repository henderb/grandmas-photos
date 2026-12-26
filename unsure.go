package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// "Not sure when" is for photos with nothing but the file's own date to go by.
// They are kept off the year shelves and gathered by folder, because one person
// who remembers can date a whole folder at once.

func monthNames() map[int]string {
	out := map[int]string{}
	for m := time.January; m <= time.December; m++ {
		out[int(m)] = m.String()
	}
	return out
}

// roughDate reads a year and perhaps a month.
func roughDate(r *http.Request) (Date, error) {
	y, err := strconv.Atoi(strings.TrimSpace(r.FormValue("year")))
	if err != nil {
		return Date{}, err
	}
	m, _ := strconv.Atoi(r.FormValue("month"))
	d := Date{Time: time.Date(y, 7, 1, 12, 0, 0, 0, time.Local), YearOnly: true}
	if m >= 1 && m <= 12 {
		d = Date{Time: time.Date(y, time.Month(m), 1, 12, 0, 0, 0, time.Local), MonthOnly: true}
	} else if y == time.Now().Year() {
		d.Time = time.Date(y, 1, 1, 12, 0, 0, 0, time.Local) // July may not have come yet
	}
	if !plausible(d.Time) {
		return Date{}, errors.New("not a likely date")
	}
	return d, nil
}

// unsureFolders lists the folders with undated photos directly in them, the
// fullest first.
func (a *App) unsureFolders() ([]Folder, error) {
	return a.unsure.get(a.store, func() ([]Folder, error) {
		sources, err := a.sourceMap()
		if err != nil {
			return nil, err
		}
		type place struct {
			source int64
			dir    string
		}
		all := map[place]*Folder{}
		last := map[place]string{}
		err = a.store.everyCopy("p.year=0", func(r []string) {
			at := place{atoi(r[0]), parent(r[1])}
			f := all[at]
			if f == nil {
				f = &Folder{Source: at.source, Path: at.dir, Name: path.Base("/" + at.dir)}
				src := sources[at.source]
				if at.dir == "" {
					f.Name = "Loose on " + src.Title()
				}
				if up := path.Base("/" + parent(at.dir)); up != "/" && !strings.HasSuffix(up, ":") {
					f.Where = "in " + up
				}
				if src.IsStick() && at.dir != "" {
					f.Where = strings.TrimSpace(f.Where + " on " + src.Title())
				}
				all[at] = f
			}
			if last[at] == r[2] {
				return // the same photo twice in one folder
			}
			last[at] = r[2]
			f.Count++
			if r[3] == "1" && len(f.Covers) < 3 {
				f.Covers = append(f.Covers, r[2])
			}
		}, "c.source_id", "c.path", "p.hash", "p.ok")
		if err != nil {
			return nil, err
		}
		out := make([]Folder, 0, len(all))
		for _, f := range all {
			out = append(out, *f)
		}
		slices.SortFunc(out, func(x, y Folder) int {
			if x.Count != y.Count {
				return y.Count - x.Count
			}
			return strings.Compare(folderKey(x.Source, x.Path), folderKey(y.Source, y.Path))
		})
		return out, nil
	})
}

func (a *App) unsurePage(w http.ResponseWriter, r *http.Request) error {
	source, _ := strconv.ParseInt(r.URL.Query().Get("s"), 10, 64)
	if source == 0 {
		return a.showUnsure(w, "", false)
	}
	at := r.URL.Query().Get("at")
	all, err := a.unsureFolders()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(f Folder) bool { return f.Source == source && f.Path == at })
	if i < 0 {
		http.Redirect(w, r, "/unsure", http.StatusSeeOther)
		return nil
	}
	res, err := a.results(fmt.Sprintf("unsure:%d:%s", source, at), 0, true)
	if err != nil {
		return err
	}
	here := all[i]
	here.Count = res.Total
	return a.page(w, "unsure", "Not sure when", "photos", "", map[string]any{"Here": here, "Results": res})
}

func (a *App) showUnsure(w http.ResponseWriter, said string, canUndo bool) error {
	all, err := a.unsureFolders()
	if err != nil {
		return err
	}
	const most = 200
	more := max(0, len(all)-most)
	return a.page(w, "unsure", "Not sure when", "photos", "", map[string]any{
		"Here": nil, "Folders": all[:len(all)-more], "More": more, "Said": said, "CanUndo": canUndo})
}

// was is what a photo's date was before someone dated its folder.
type was struct {
	ID    int64
	Taken string
	Rank  int
}

func (a *App) dateFolder(w http.ResponseWriter, r *http.Request) error {
	d, err := roughDate(r)
	if err != nil {
		return a.showUnsure(w, "That year doesn’t look right, so I haven’t changed anything.", false)
	}
	d.Rank = rankGiven
	query, ok := inFolder("unsure:" + r.FormValue("s") + ":" + r.FormValue("at"))
	if !ok {
		return a.showUnsure(w, "", false)
	}
	ids, err := a.store.Search(query)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return a.showUnsure(w, "", false)
	}
	if err := a.store.DateAll(ids, d); err != nil {
		return err
	}
	when := fmt.Sprint(d.Year())
	if d.MonthOnly {
		when = d.Format("January 2006")
	}
	are := "are"
	if len(ids) == 1 {
		are = "is"
	}
	return a.showUnsure(w, fmt.Sprintf("Thank you. %s %s now in %s.", plural(len(ids), "photo"), are, when), true)
}

func (a *App) undoDates(w http.ResponseWriter, r *http.Request) error {
	n, err := a.store.UndoDates()
	if err != nil {
		return err
	}
	return a.showUnsure(w, fmt.Sprintf("Undone. %s back here.", plural(n, "photo")), false)
}

// DateAll gives photos a date someone remembered, and keeps what they had.
func (s *Store) DateAll(ids []int64, d Date) error {
	defer s.version.Add(1)
	return s.tx(func(tx *sql.Tx) error {
		before := make([]was, 0, len(ids))
		for _, id := range ids {
			b := was{ID: id}
			if err := tx.QueryRow("SELECT taken, date_rank FROM photos WHERE id=?", id).Scan(&b.Taken, &b.Rank); err != nil {
				return err
			}
			before = append(before, b)
			if _, err := tx.Exec("UPDATE photos SET taken=?, date_rank=?, year=?, md=? WHERE id=?", d.Taken(), d.Rank, d.OnShelf(), d.MD(), id); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(before)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO settings(key,value) VALUES('dated',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(raw))
		return err
	})
}

// UndoDates takes back the last DateAll, except for photos changed since.
func (s *Store) UndoDates() (n int, err error) {
	var before []was
	json.Unmarshal([]byte(s.Setting("dated", "[]")), &before)
	defer s.version.Add(1)
	err = s.tx(func(tx *sql.Tx) error {
		for _, b := range before {
			res, err := tx.Exec("UPDATE photos SET taken=?, date_rank=?, year=0, md=0 WHERE id=? AND date_rank=?", b.Taken, b.Rank, b.ID, rankGiven)
			if err != nil {
				return err
			}
			if c, err := res.RowsAffected(); err == nil {
				n += int(c)
			}
		}
		_, err := tx.Exec("DELETE FROM settings WHERE key='dated'")
		return err
	})
	return n, err
}
