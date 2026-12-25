package main

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// How we know a photo's date, from guess to certain.
const (
	rankFile   = 0 // the file's own date: often when it was copied
	rankEdited = 1 // date the camera software last saved it (also used by scanners)
	rankFolder = 2 // a year in the folder name
	rankName   = 3 // a full date in the file name
	rankCamera = 4 // the camera wrote it when the shutter clicked
	rankPerson = 9 // someone corrected it
)

type Date struct {
	time.Time
	Rank     int
	YearOnly bool
}

func (d Date) Taken() string { return d.Format("2006-01-02T15:04:05") }
func (d Date) MD() int {
	if d.YearOnly {
		return 0
	}
	return int(d.Month())*100 + d.Day()
}

var (
	fullDate = regexp.MustCompile(`(?:^|\D)((?:19|20)\d\d)[-_. ]?(0[1-9]|1[0-2])[-_. ]?(0[1-9]|[12]\d|3[01])(?:\D|$|\d{6}(?:\D|$))`)
)

func plausible(t time.Time) bool {
	return t.Year() >= 1900 && t.Before(time.Now().Add(48*time.Hour))
}

// bestDate weighs everything we know. rel is the path within the stick.
func bestDate(original, edited time.Time, rel string, mtime time.Time) Date {
	if plausible(original) && original.Year() >= 1990 {
		return Date{Time: original, Rank: rankCamera}
	}
	if m := fullDate.FindStringSubmatch(path.Base(rel)); m != nil {
		if t, err := time.ParseInLocation("20060102", m[1]+m[2]+m[3], time.Local); err == nil && plausible(t) {
			return Date{Time: t, Rank: rankName}
		}
	}
	// Deepest folder first: "Old albums 1990-2005/1997 Hawaii".
	folders := strings.Split(path.Dir(rel), "/")
	for i := len(folders) - 1; i >= 0; i-- {
		if m := fullDate.FindStringSubmatch(folders[i]); m != nil {
			if t, err := time.ParseInLocation("20060102", m[1]+m[2]+m[3], time.Local); err == nil && plausible(t) {
				return Date{Time: t, Rank: rankName}
			}
		}
		// "1998 to 2015 Pictures" says nothing about any one photo.
		if y := onlyYear(folders[i]); y > 0 {
			// If the file's own date agrees on the year, keep its month and day.
			for _, t := range []time.Time{edited, mtime} {
				if t.Year() == y {
					return Date{Time: t, Rank: rankFolder}
				}
			}
			if y <= time.Now().Year() {
				return Date{Time: time.Date(y, 7, 1, 0, 0, 0, 0, time.Local), Rank: rankFolder, YearOnly: true}
			}
		}
	}
	if plausible(edited) && edited.Year() >= 1990 {
		return Date{Time: edited, Rank: rankEdited}
	}
	return Date{Time: mtime, Rank: rankFile}
}

// onlyYear is the year a folder is named for, or 0 if it names none or several.
func onlyYear(folder string) int {
	found := 0
	for _, w := range strings.FieldsFunc(folder, func(r rune) bool { return r < '0' || r > '9' }) {
		if y, err := strconv.Atoi(w); err == nil && len(w) == 4 && y >= 1900 && y < 2100 {
			if found != 0 && found != y {
				return 0
			}
			found = y
		}
	}
	return found
}
