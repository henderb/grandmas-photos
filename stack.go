package main

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"image"
	"image/jpeg"
	"log"
	"math/bits"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/image/draw"
)

// People take the same picture five times to get one good one. Those are shown
// as one, with the others a click away.

const (
	stackGap  = 60 * time.Second // between one shot and the next
	stackNear = 10               // of 64: how different two shots may look
	stackFar  = 14               // and how far it may drift from the first
)

// lookOf boils a picture down to 64 bits: whether each of 8 by 8 patches is
// brighter than its neighbor. Two shots of the same thing differ in few of them.
func lookOf(img image.Image) int64 {
	small := image.NewRGBA(image.Rect(0, 0, 9, 8))
	draw.BiLinear.Scale(small, small.Bounds(), img, img.Bounds(), draw.Src, nil)
	light := func(x, y int) int {
		c := small.RGBAAt(x, y)
		return 299*int(c.R) + 587*int(c.G) + 114*int(c.B)
	}
	var look uint64
	for y := range 8 {
		for x := range 8 {
			look <<= 1
			// A little margin, so plain sky and paper don't give random answers.
			if light(x, y) > light(x+1, y)+1500 {
				look |= 1
			}
		}
	}
	if look == 0 {
		look = 1 // 0 means we haven't looked yet
	}
	return int64(look)
}

func alike(a, b int64) int { return bits.OnesCount64(uint64(a) ^ uint64(b)) }

// plain pictures are too empty to compare.
func plain(look int64) bool { n := bits.OnesCount64(uint64(look)); return n < 6 || n > 58 }

// listing is the photos on a page, in order. With stacks, ids has one photo
// from each, and the rest are found through it.
type listing struct {
	ids    []int64
	total  int
	stacks map[int64][]int64 // by the one shown, itself included
	shown  map[int64]int64   // from any photo in a stack to the one shown
}

func (l listing) lead(id int64) int64 {
	if x := l.shown[id]; x != 0 {
		return x
	}
	return id
}

// Search returns every matching photo, newest first, then the ones we can't date.
func (s *Store) Search(q Query) ([]int64, error) {
	l, err := s.find(q, false)
	return l.ids, err
}

func (s *Store) find(q Query, stack bool) (listing, error) {
	// Sorting here is much quicker than asking the database to.
	var rows sql.NullString
	if err := s.db.QueryRow("SELECT group_concat((year>0)||taken||char(31)||id||char(31)||(CASE WHEN date_rank="+itoa(rankCamera)+" AND kind='photo' THEN look ELSE 0 END)||char(31)||fav, char(30)) FROM photos WHERE "+strings.Join(q.where, " AND "), q.args...).Scan(&rows); err != nil || rows.String == "" {
		return listing{}, err
	}
	type hit struct {
		taken    string
		id, look int64
		fav      bool
	}
	hits := make([]hit, 0, strings.Count(rows.String, rowSep)+1)
	for r := range strings.SplitSeq(rows.String, rowSep) {
		taken, rest, _ := strings.Cut(r, fieldSep)
		id, rest, _ := strings.Cut(rest, fieldSep)
		look, fav, _ := strings.Cut(rest, fieldSep)
		hits = append(hits, hit{taken, atoi(id), atoi(look), fav == "1"})
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(strings.Compare(b.taken, a.taken), cmp.Compare(b.id, a.id))
	})
	out := listing{ids: make([]int64, 0, len(hits)), total: len(hits)}
	for i := 0; i < len(hits); {
		end := i + 1
		for stack && end < len(hits) && end-i < 60 && together(hits[end-1].taken, hits[end].taken) &&
			!plain(hits[i].look) && !plain(hits[end].look) &&
			alike(hits[end-1].look, hits[end].look) <= stackNear && alike(hits[i].look, hits[end].look) <= stackFar {
			end++
		}
		lead := hits[i].id // the last one taken: she stopped when she had a good one
		if end-i > 1 {
			if out.stacks == nil {
				out.stacks, out.shown = map[int64][]int64{}, map[int64]int64{}
			}
			if f := slices.IndexFunc(hits[i:end], func(h hit) bool { return h.fav }); f >= 0 {
				lead = hits[i+f].id
			}
			for _, h := range hits[i:end] {
				out.stacks[lead] = append(out.stacks[lead], h.id)
				out.shown[h.id] = lead
			}
			slices.Reverse(out.stacks[lead]) // in the order they were taken
		}
		out.ids = append(out.ids, lead)
		i = end
	}
	return out, nil
}

// together compares two times written like "12015-12-25T10:11:12", later first.
func together(a, b string) bool {
	if len(a) != len(b) || len(a) < 12 || a[:11] != b[:11] {
		return false
	}
	const layout = "2006-01-02T15:04:05"
	x, err1 := time.Parse(layout, a[1:])
	y, err2 := time.Parse(layout, b[1:])
	return err1 == nil && err2 == nil && x.Sub(y) <= stackGap
}

// lookAgain fills in how photos look for those read before version 9. It works
// from the small pictures, so no sticks are needed.
func (l *Library) lookAgain(ctx context.Context) {
	done, last := 0, int64(0)
	for ctx.Err() == nil {
		rows, err := l.store.db.Query("SELECT id, hash FROM photos WHERE id>? AND look=0 AND ok=1 ORDER BY id LIMIT 200", last)
		if err != nil {
			log.Printf("looks: %v", err)
			return
		}
		type one struct {
			id   int64
			hash string
			look int64
		}
		var batch []one
		for rows.Next() {
			var o one
			if err := rows.Scan(&o.id, &o.hash); err == nil {
				batch = append(batch, o)
			}
		}
		rows.Close()
		if len(batch) == 0 {
			break
		}
		last = batch[len(batch)-1].id
		for i := range batch {
			data, err := os.ReadFile(l.thumbPath(batch[i].hash))
			if err != nil {
				continue
			}
			if img, err := jpeg.Decode(bytes.NewReader(data)); err == nil {
				batch[i].look = lookOf(img)
			}
		}
		err = l.store.tx(func(tx *sql.Tx) error {
			for _, o := range batch {
				if o.look != 0 {
					if _, err := tx.Exec("UPDATE photos SET look=? WHERE id=?", o.look, o.id); err != nil {
						return err
					}
					done++
				}
			}
			return nil
		})
		if err != nil {
			log.Printf("looks: %v", err)
			return
		}
	}
	if done > 0 {
		log.Printf("looks: %d photos compared", done)
	}
}
