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
	rankFolder = 2 // a year or month in the file or folder name
	rankName   = 3 // a full date in the file or folder name
	rankCamera = 4 // the camera wrote it when the shutter clicked
	rankGiven  = 8 // someone said when a whole folder was taken
	rankPerson = 9 // someone corrected it
)

type Date struct {
	time.Time
	Rank      int
	YearOnly  bool
	MonthOnly bool
}

func (d Date) Taken() string { return d.Format("2006-01-02T15:04:05") }

// Unsure is when all we have is the file's own date, which is often just when
// it was copied, downloaded or scanned.
func (d Date) Unsure() bool { return d.Rank <= rankEdited }

// OnShelf is the year it's filed under, or 0 if we're not sure enough.
func (d Date) OnShelf() int {
	if d.Unsure() {
		return 0
	}
	return d.Year()
}

// MD is month*100 + day, with 0 for what isn't known.
func (d Date) MD() int {
	switch {
	case d.YearOnly || d.Unsure():
		return 0
	case d.MonthOnly:
		return int(d.Month()) * 100
	}
	return int(d.Month())*100 + d.Day()
}

func plausible(t time.Time) bool {
	return t.Year() >= 1900 && t.Before(time.Now().Add(48*time.Hour))
}

// bestDate weighs everything we know. rel is the path within the stick.
func bestDate(original, edited time.Time, rel string, mtime time.Time) Date {
	if plausible(original) && original.Year() >= 1990 {
		return Date{Time: original, Rank: rankCamera}
	}
	g := guessDate(rel)
	on := func(y, m, d int) time.Time { return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.Local) }
	if g.year > 0 && g.month > 0 && g.day > 0 && !g.loose {
		return Date{Time: on(g.year, g.month, g.day), Rank: rankName}
	}
	if g.year > 0 {
		// If the file's own date agrees, keep its month and day.
		for _, t := range []time.Time{edited, mtime} {
			if t.Year() >= g.year && t.Year() <= g.last && (g.month == 0 || int(t.Month()) == g.month) {
				return Date{Time: t, Rank: rankFolder}
			}
		}
		if g.month > 0 {
			return Date{Time: on(g.year, g.month, max(g.day, 1)), Rank: rankFolder}
		}
		return Date{Time: on((g.year+g.last)/2, 7, 1), Rank: rankFolder, YearOnly: true}
	}
	if plausible(edited) && edited.Year() >= 1990 {
		return Date{Time: edited, Rank: rankEdited}
	}
	return Date{Time: mtime, Rank: rankFile}
}

// better says whether date a should replace b: stronger evidence first, then
// the more exact of two in the same year, then the earlier.
func better(a, b Date) bool {
	if a.Rank != b.Rank {
		return a.Rank > b.Rank
	}
	if a.Year() == b.Year() && a.YearOnly != b.YearOnly {
		return b.YearOnly
	}
	return a.Taken() < b.Taken()
}

// guess is what the names of a file and its folders say about its date.
type guess struct {
	year, last int  // the same unless we only know a few years, like "1980s"
	month, day int  // 0 when not known
	loose      bool // the day comes from a holiday, not from a written date
}

// guessDate reads the file name first, then its folders, deepest first:
// "Old albums 1990-2005/1997 Hawaii/scan3.jpg" is from 1997.
func guessDate(rel string) guess {
	rel = userFolder.ReplaceAllString(rel, "")
	folders := strings.Split(path.Dir(rel), "/")
	base := path.Base(rel)
	g := readName(strings.TrimSuffix(base, path.Ext(base)), true)
	for i := len(folders) - 1; i >= 0; i-- {
		n := readName(folders[i], false)
		switch {
		case n.year == 0 && g.year == 0 && g.month == 0:
			g = n // "June", perhaps inside "1998"
		case n.year == 0:
		case g.year == 0:
			if n.month == 0 && n.year == n.last {
				n.month, n.day, n.loose = g.month, g.day, g.loose
			}
			g = n
		case n.year == n.last && g.year != g.last && n.year >= g.year && n.year <= g.last:
			g = n // "1985/80s party"
		case n.year == n.last && g.year == g.last && n.year == g.year:
			if g.month == 0 || g.month == n.month && (g.day == 0 || g.loose) && n.day > 0 && !n.loose {
				g = n
			}
		}
	}
	return g
}

const (
	year4 = `((?:19|20)\d\d)`
	month = `(jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sept?(?:ember)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)`
)

var (
	fullDate    = regexp.MustCompile(`(?:^|\D)` + year4 + `[-_. ]?(0[1-9]|1[0-2])[-_. ]?(0[1-9]|[12]\d|3[01])(?:\D|$|\d{6}(?:\D|$))`)
	usDate      = regexp.MustCompile(`(?:^|\D)(0?[1-9]|1[0-2])([-_. ])(0?[1-9]|[12]\d|3[01])([-_. ])((?:19|20)?\d\d)(?:\D|$)`)
	monthFirst  = regexp.MustCompile(`(?:^|[^a-z])` + month + `[ ._,-]*(?:(\d{1,2})(?:st|nd|rd|th)?[ ._,-]+)?('?\d\d|` + year4 + `)(?:\D|$)`)
	dayFirst    = regexp.MustCompile(`(?:^|\D)(\d{1,2})(?:st|nd|rd|th)?[ ._-]*` + month + `[ ._,-]*('\d\d|` + year4 + `)(?:\D|$)`)
	yearFirst   = regexp.MustCompile(`(?:^|\D)` + year4 + `[ ._,-]*` + month + `(?:[^a-z]|$)`)
	yearMonth   = regexp.MustCompile(`(?:^|\D)` + year4 + `[-_. ](0[1-9]|1[0-2])(?:\D|$)`)
	monthYear   = regexp.MustCompile(`(?:^|\D)(0?[1-9]|1[0-2])[-_.]` + year4 + `(?:\D|$)`)
	onlyMonth   = regexp.MustCompile(`^(?:\d{0,2}[ ._-]*` + month + `|(0[1-9]|1[0-2]))$`)
	shortYear   = regexp.MustCompile(`(?:^|[^a-z0-9])'(\d\d)(?:[^\d's]|$)`)
	shortTens   = regexp.MustCompile(`(?:^|[^\da-z])'?([3-9]0)'?s(?:[^a-z]|$)`)
	someonesAge = regexp.MustCompile(`\b(?:his|her|their|my|your|our)\b`)
	userFolder  = regexp.MustCompile(`(?i)^[a-z]:/users/[^/]+/`) // "jane1945" is a person
	digits      = regexp.MustCompile(`\d+`)

	// Years that aren't when the photo was taken.
	notAfter  = regexp.MustCompile(`^(?: ?x ?\d| ?px| *(?:items?|folders?|files?)\b|(?: [a-z.]+){1,3} (?:st|street|ave|avenue|rd|road|ln|lane|dr|drive|blvd|hwy|highway)\b| (?:model|ford|chevy|chevrolet|dodge|buick|cadillac|plymouth|pontiac|oldsmobile|chrysler|studebaker|packard|mercury|corvette|mustang|jeep|truck|car|tractor|john deere)\b)`)
	notBefore = regexp.MustCompile(`(?:\d ?x ?|\b(?:built|since|est\.?|established)(?: in)? )$`)
	// Cameras and scanners number their files: IMG_1987, 100_1987, Scan 1987.
	counter = regexp.MustCompile(`(?:\d[-_]|(?:^|[^a-z])(?:[a-z]|img|imgp|image|images|dsc|dscn|dscf|dsci|sdc|cimg|dcp|mvc|mvi|mov|vid|video|pict|pic|pics|picture|photo|scan|scanned|scn|sam|sany|hpim|kic|gopr|pano|snapshot|screenshot|clip|file|page|no|num|number|untitled|copy)[-_ .(#]*)$`)

	holidays = []struct {
		word       *regexp.Regexp
		month, day int
	}{
		{regexp.MustCompile(`christmas|x-?mas`), 12, 25},
		{regexp.MustCompile(`halloween`), 10, 31},
		{regexp.MustCompile(`thanksgiving`), 11, 25},
		{regexp.MustCompile(`valentine`), 2, 14},
		{regexp.MustCompile(`(?:4th|fourth) (?:of )?july`), 7, 4},
	}
)

// readName finds a date in one file or folder name, the way a person would.
func readName(name string, file bool) guess {
	s := strings.NewReplacer("’", "'", "‘", "'", "`", "'", "–", "-", "—", "-").Replace(strings.ToLower(name))
	num := func(v string) int { n, _ := strconv.Atoi(v); return n }
	exact := func(y, m, d int) guess {
		t := time.Date(y, time.Month(m), max(d, 1), 0, 0, 0, 0, time.Local)
		if !plausible(t) || int(t.Month()) != m {
			return guess{}
		}
		return guess{year: y, last: y, month: m, day: d}
	}
	if m := fullDate.FindStringSubmatch(s); m != nil {
		if g := exact(num(m[1]), num(m[2]), num(m[3])); g.year > 0 {
			return g
		}
	}
	if m := usDate.FindStringSubmatch(s); m != nil && m[2] == m[4] {
		// "1 2 03" and "1_2_03" are more likely counting than a date.
		if len(m[5]) == 4 || m[2] == "-" || m[2] == "." || m[2] == "_" && num(m[5]) > 31 {
			if g := exact(fullYear(m[5]), num(m[1]), num(m[3])); g.year > 0 {
				return g
			}
		}
	}
	if m := dayFirst.FindStringSubmatch(s); m != nil {
		if g := exact(fullYear(m[3]), monthNumber(m[2]), num(m[1])); g.year > 0 {
			return g
		}
	}
	if m := monthFirst.FindStringSubmatch(s); m != nil {
		// "June 98" is a year on a folder, "June 12" is not.
		if len(m[3]) != 2 || m[2] != "" || !file && num(m[3]) > 31 {
			if g := exact(fullYear(m[3]), monthNumber(m[1]), num(m[2])); g.year > 0 {
				return g
			}
		}
	}
	if m := yearFirst.FindStringSubmatch(s); m != nil {
		if g := exact(num(m[1]), monthNumber(m[2]), 0); g.year > 0 {
			return g
		}
	}
	if !file {
		if m := yearMonth.FindStringSubmatch(s); m != nil {
			if g := exact(num(m[1]), num(m[2]), 0); g.year > 0 {
				return g
			}
		}
		if m := monthYear.FindStringSubmatch(s); m != nil {
			if g := exact(num(m[2]), num(m[1]), 0); g.year > 0 {
				return g
			}
		}
	}

	var g guess
	see := func(from, to int) {
		if g.year == 0 || from < g.year {
			g.year = from
		}
		g.last = max(g.last, to)
	}
	thisYear := time.Now().Year()
	for _, at := range digits.FindAllStringIndex(s, -1) {
		y := num(s[at[0]:at[1]])
		before, after := s[:at[0]], s[at[1]:]
		if at[1]-at[0] != 4 || y < 1900 || y > thisYear || notAfter.MatchString(after) || notBefore.MatchString(before) || file && counter.MatchString(before) {
			continue
		}
		if tens := strings.TrimPrefix(after, "'"); y%10 == 0 && strings.HasPrefix(tens, "s") && (len(tens) == 1 || tens[1] < 'a' || tens[1] > 'z') {
			see(y, min(y+9, thisYear))
			continue
		}
		see(y, y)
		// "1998-99"
		if !file && len(after) >= 3 && after[0] == '-' && (len(after) == 3 || after[3] < '0' || after[3] > '9') {
			if yy, err := strconv.Atoi(after[1:3]); err == nil && yy > 12 && yy > y%100 {
				see(y, min(y-y%100+yy, thisYear))
			}
		}
	}
	if g.year == 0 {
		if m := shortYear.FindStringSubmatch(s); m != nil {
			see(fullYear(m[1]), fullYear(m[1]))
		} else if m := shortTens.FindStringSubmatch(s); m != nil && !someonesAge.MatchString(s) {
			see(1900+num(m[1]), 1909+num(m[1]))
		}
	}
	if g.last-g.year > 10 {
		return guess{} // "1998 to 2015 Pictures" says little about any one photo
	}
	if g.year != g.last {
		return g
	}
	for _, h := range holidays {
		if h.word.MatchString(s) {
			g.month, g.day, g.loose = h.month, h.day, true
			return g
		}
	}
	if m := onlyMonth.FindStringSubmatch(s); m != nil && !file && g.year == 0 {
		if g.month = num(m[2]); g.month == 0 {
			g.month = monthNumber(m[1])
		}
	}
	return g
}

func monthNumber(s string) int {
	return strings.Index("janfebmaraprmayjunjulaugsepoctnovdec", s[:3])/3 + 1
}

// fullYear turns "98" or "'98" into 1998 and "05" into 2005.
func fullYear(s string) int {
	y, _ := strconv.Atoi(strings.TrimPrefix(s, "'"))
	switch {
	case y >= 100:
		return y
	case y > time.Now().Year()%100:
		return 1900 + y
	}
	return 2000 + y
}
