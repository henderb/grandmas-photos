package main

import (
	"cmp"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// normalise turns "Emma's_Birthday-2009" into "emmas birthday 2009".
func normalise(s string) string {
	var b strings.Builder
	prev := ' '
	for _, r := range norm.NFD.String(s) {
		switch {
		case unicode.Is(unicode.Mn, r) || r == '\'' || r == '’':
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			// Split "EmmaBirthday" and "beach2009" into words.
			if unicode.IsLower(prev) && unicode.IsUpper(r) || unicode.IsDigit(prev) != unicode.IsDigit(r) && prev != ' ' {
				b.WriteByte(' ')
			}
			b.WriteRune(unicode.ToLower(r))
			prev = r
		default:
			if prev != ' ' {
				b.WriteByte(' ')
			}
			prev = ' '
		}
	}
	return strings.TrimSpace(b.String())
}

// addWords merges new text into a " word word " list without repeats.
func addWords(have string, texts ...string) string {
	seen := map[string]bool{}
	list := strings.Fields(have)
	for _, w := range list {
		seen[w] = true
	}
	for _, t := range texts {
		for _, w := range strings.Fields(normalise(t)) {
			if !seen[w] {
				seen[w] = true
				list = append(list, w)
			}
		}
	}
	return " " + strings.Join(list, " ") + " "
}

// Folders that say nothing about the photos inside them.
var dullFolders = map[string]bool{"dcim": true, "from the desktop": true, "users": true, "pictures": true, "my pictures": true, "documents": true, "desktop": true, "downloads": true, "onedrive": true, "appdata": true}

// searchPath picks the parts of a path a person might search for.
func searchPath(p string) string {
	parts := strings.Split(strings.ReplaceAll(p, "\\", "/"), "/")
	if len(parts) > 2 && strings.HasSuffix(parts[0], ":") && strings.EqualFold(parts[1], "users") {
		parts = parts[3:] // C:/Users/Name
	}
	var out []string
	for i, x := range parts {
		if i == len(parts)-1 {
			if dot := strings.LastIndex(x, "."); dot > 0 {
				x = x[:dot]
			}
		}
		if x != "" && !dullFolders[strings.ToLower(x)] && !strings.HasSuffix(x, ":") {
			out = append(out, x)
		}
	}
	return strings.Join(out, " ")
}

// Query is what we understood from what she typed.
type Query struct {
	where  []string
	args   []any
	strict []string // the same, leaving out words a picture search can judge better
	sargs  []any
	Visual []string // those words: "dog", "beach", "christmas"
	Labels []string // read back to her: "December", "2015", "“emma”"
	Fixed  []string // spelling we corrected
}

func (q *Query) and(label, cond string, args ...any) {
	q.where = append(q.where, "("+cond+")")
	q.args = append(q.args, args...)
	if label != "" {
		q.Labels = append(q.Labels, label)
	}
}

// must is a condition that is a plain fact: a year, a stick, a person.
func (q *Query) must(label, cond string, args ...any) {
	q.and(label, cond, args...)
	q.strict = append(q.strict, "("+cond+")")
	q.sargs = append(q.sargs, args...)
}

type dateWord struct {
	label string
	cond  string // on md
}

var months = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"}

// dateWords are the words that mean a time of year. Each also matches the word
// itself, because June may be a friend and Christmas may be a folder.
var dateWords = func() map[string]dateWord {
	m := map[string]dateWord{
		"christmas":    {"Christmas time", "md BETWEEN 1220 AND 1231"},
		"xmas":         {"Christmas time", "md BETWEEN 1220 AND 1231"},
		"halloween":    {"Halloween", "md BETWEEN 1029 AND 1101"},
		"thanksgiving": {"Thanksgiving time", "md BETWEEN 1121 AND 1129"},
		"valentines":   {"Valentine’s Day", "md = 214"},
		"easter":       {"Easter time", easterCond()},
		"spring":       {"Spring", "md BETWEEN 301 AND 531"},
		"summer":       {"Summer", "md BETWEEN 601 AND 831"},
		"autumn":       {"Fall", "md BETWEEN 901 AND 1130"},
		"fall":         {"Fall", "md BETWEEN 901 AND 1130"},
		"winter":       {"Winter", "md >= 1201 OR md BETWEEN 101 AND 229"},
	}
	for i, name := range months {
		d := dateWord{strings.ToUpper(name[:1]) + name[1:], fmt.Sprintf("md BETWEEN %d AND %d", (i+1)*100+1, (i+1)*100+31)}
		m[name] = d
		if len(name) > 4 {
			m[name[:3]] = d
		}
	}
	m["sept"] = m["september"]
	return m
}()

func easterCond() string {
	var c []string
	for y := 1950; y <= time.Now().Year(); y++ {
		// Anonymous Gregorian algorithm.
		a, b, cc := y%19, y/100, y%100
		d, e := b/4, b%4
		g := (8*b + 13) / 25
		h := (19*a + b - d - g + 15) % 30
		i, k := cc/4, cc%4
		l := (32 + 2*e + 2*i - h - k) % 7
		m := (a + 11*h + 22*l) / 451
		n := h + l - 7*m + 114
		day := time.Date(y, time.Month(n/31), n%31+1, 0, 0, 0, 0, time.UTC)
		from, to := day.AddDate(0, 0, -3), day.AddDate(0, 0, 1)
		c = append(c, fmt.Sprintf("year=%d AND md BETWEEN %d AND %d", y, int(from.Month())*100+from.Day(), int(to.Month())*100+to.Day()))
	}
	return strings.Join(c, " OR ")
}

var fillers = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields("a an the of in on at from with and my our me i to for is are was photo photos picture pictures pic pics image images show find all some taken during time day please") {
		m[w] = true
	}
	return m
}()

var (
	decade    = regexp.MustCompile(`\b((?:19|20)\d)0'?s\b`)
	yearSpan  = regexp.MustCompile(`\b((?:19|20)\d\d)\s*(?:-|–|to)\s*((?:19|20)\d\d)\b`)
	stickNo   = regexp.MustCompile(`(?i)\b(?:usb\s+)?stick\s*(?:number|no\.?|#)?\s*(\d+)\b`)
	phrases   = regexp.MustCompile(`(?i)\b(this year|last year|this month|last month|last christmas|this week|last week|today|yesterday|on this day|new year'?s?(?: eve| day)?|(?:4th|fourth) of july|july (?:4th|fourth))\b`)
	thisPC    = regexp.MustCompile(`(?i)\b(?:on )?(?:this|the|my) computer\b`)
	possessor = regexp.MustCompile(`['’]s\b`)
)

func ymd(t time.Time) string { return t.Format("2006-01-02") }

// understand reads one side of an "or". Everything in it must match.
func (s *Store) understand(text string, sources []Source, q *Query) (parts []clue) {
	fact := func(kind, label, cond string, args ...any) {
		parts = append(parts, clue{kind: kind, label: label, cond: cond, args: args, fact: true})
	}
	look := func(kind, word, label, cond string, args ...any) {
		parts = append(parts, clue{kind: kind, label: label, cond: cond, args: args, visual: word})
	}
	today := time.Now()
	take := func(re *regexp.Regexp, fn func(m []string)) {
		for {
			m := re.FindStringSubmatchIndex(text)
			if m == nil {
				return
			}
			fn(re.FindStringSubmatch(text))
			text = text[:m[0]] + " " + text[m[1]:]
		}
	}
	between := func(label string, from, to time.Time) {
		fact("when", label, "taken >= ? AND taken < ?", ymd(from), ymd(to))
	}
	take(phrases, func(m []string) {
		p := strings.ToLower(m[1])
		y, mo, d := today.Date()
		day := time.Date(y, mo, d, 0, 0, 0, 0, time.Local)
		first := time.Date(y, mo, 1, 0, 0, 0, 0, time.Local)
		switch {
		case p == "this year":
			fact("year", "This year", "year=?", y)
		case p == "last year":
			fact("year", "Last year", "year=?", y-1)
		case p == "this month":
			between("This month", first, first.AddDate(0, 1, 0))
		case p == "last month":
			between("Last month", first.AddDate(0, -1, 0), first)
		case p == "this week":
			between("The last 7 days", day.AddDate(0, 0, -6), day.AddDate(0, 0, 1))
		case p == "last week":
			between("Last week", day.AddDate(0, 0, -13), day.AddDate(0, 0, -6))
		case p == "today":
			between("Today", day, day.AddDate(0, 0, 1))
		case p == "yesterday":
			between("Yesterday", day.AddDate(0, 0, -1), day)
		case p == "on this day":
			fact("season", today.Format("January 2")+", any year", "md=? AND date_rank>=?", int(mo)*100+d, rankName)
		case p == "last christmas":
			if mo == 12 && d > 26 {
				y++
			}
			fact("when", fmt.Sprintf("Christmas %d", y-1), "year=? AND md BETWEEN 1220 AND 1231", y-1)
		case strings.HasPrefix(p, "new year"):
			fact("season", "New Year", "md=1231 OR md=101 OR words LIKE '% new year%'")
		default:
			fact("season", "4th of July", "md=704")
		}
	})
	take(yearSpan, func(m []string) {
		fact("year", m[1]+" to "+m[2], "year BETWEEN ? AND ?", m[1], m[2])
	})
	take(decade, func(m []string) {
		from, _ := strconv.Atoi(m[1] + "0")
		fact("year", fmt.Sprintf("the %ds", from), "year BETWEEN ? AND ?", from, from+9)
	})
	take(stickNo, func(m []string) {
		n, _ := strconv.Atoi(m[1])
		var id int64 = -1
		for _, x := range sources {
			if x.IsStick() && x.Number == n {
				id = x.ID
			}
		}
		fact("place", "on Stick "+m[1], "id IN (SELECT photo_id FROM copies WHERE source_id=?)", id)
	})
	take(thisPC, func([]string) {
		for _, x := range sources {
			if !x.IsStick() {
				fact("place", "on this computer", "id IN (SELECT photo_id FROM copies WHERE source_id=?)", x.ID)
			}
		}
	})

	words := strings.Fields(normalise(possessor.ReplaceAllString(text, " ")))
	isDay := func(i int) int {
		if i < 0 || i >= len(words) {
			return 0
		}
		n, err := strconv.Atoi(words[i])
		if err != nil || n < 1 || n > 31 || len(words[i]) > 2 {
			return 0
		}
		return n
	}
	used := make([]bool, len(words))
	for i, w := range words {
		if used[i] {
			continue
		}
		if n, err := strconv.Atoi(w); err == nil && len(w) == 4 && n >= 1900 && n <= today.Year()+1 {
			fact("year", w, "year=?", n)
			continue
		}
		switch w {
		case "favourite", "favourites", "favorite", "favorites", "favs":
			fact("favorite", "Favorites", "fav=1")
			continue
		case "video", "videos", "movie", "movies", "film", "films":
			fact("video", "Videos", "kind='video'")
			continue
		case "th", "st", "nd", "rd", "s":
			if i > 0 && (used[i-1] || isDay(i-1) > 0) {
				continue
			}
		}
		if fillers[w] {
			continue
		}
		dw, ok := dateWords[w]
		if !ok {
			w, dw, ok = s.correct(w, sources, q)
		}
		if ok {
			if mi := monthIndex(dw.label); mi > 0 {
				j := i - 1
				if j >= 0 && (words[j] == "th" || words[j] == "st" || words[j] == "nd" || words[j] == "rd" || words[j] == "of") {
					j--
				}
				if j >= 0 && words[j] == "th" {
					j--
				}
				day := isDay(i + 1)
				if day > 0 {
					used[i+1] = true
				} else if day = isDay(j); day > 0 && !used[j] {
					// The number was skipped when we passed it, see below.
				} else {
					day = 0
				}
				if day > 0 {
					fact("season", fmt.Sprintf("%s %d", dw.label, day), "md=?", mi*100+day)
					continue
				}
			}
			cond, arg := dw.cond+" OR words LIKE ?", "% "+w+"%"
			if monthIndex(dw.label) > 0 {
				fact("season", dw.label, cond, arg)
			} else {
				look("season", w, dw.label, cond, arg)
			}
			continue
		}
		// "12 june": leave the 12 for the month that follows it.
		if isDay(i) > 0 {
			next := i + 1
			for next < len(words) && (words[next] == "th" || words[next] == "st" || words[next] == "nd" || words[next] == "rd" || words[next] == "of") {
				next++
			}
			if next < len(words) {
				if d, ok := dateWords[words[next]]; ok && monthIndex(d.label) > 0 && isDay(next+1) == 0 {
					continue
				}
			}
		}
		cond, args := "words LIKE ?", []any{"% " + w + "%"}
		others := otherForms(w)
		for _, o := range others {
			cond += " OR words LIKE ?"
			args = append(args, "% "+o+" %")
		}
		for _, x := range sources {
			about := addWords("", x.Name, x.Label, x.KeptIn, x.Colour)
			if x.IsStick() && (strings.Contains(about, " "+w) || slices.ContainsFunc(others, func(o string) bool { return strings.Contains(about, " "+o+" ") })) {
				// "red" or "church" finds everything on that stick.
				cond += fmt.Sprintf(" OR id IN (SELECT photo_id FROM copies WHERE source_id=%d)", x.ID)
			}
		}
		if s.isPerson(w) {
			fact("word", "“"+w+"”", cond, args...)
			continue
		}
		look("word", w, "“"+w+"”", cond, args...)
	}
	return parts
}

func monthIndex(label string) int {
	for i, m := range months {
		if strings.EqualFold(m, label) {
			return i + 1
		}
	}
	return 0
}

// correct fixes a typo when a word matches nothing: "chrismas" → "christmas".
func (s *Store) correct(w string, sources []Source, q *Query) (string, dateWord, bool) {
	if len([]rune(w)) < 4 {
		return w, dateWord{}, false
	}
	if _, err := strconv.Atoi(w); err == nil {
		return w, dateWord{}, false
	}
	known := s.vocabulary(sources)
	for k := range known {
		if strings.HasPrefix(k, w) {
			return w, dateWord{}, false
		}
	}
	for _, o := range otherForms(w) {
		if _, date := dateWords[o]; known[o] > 0 && !date {
			return w, dateWord{}, false // "birds", when they're all called "bird"
		}
	}
	limit := 1
	if len([]rune(w)) >= 7 {
		limit = 2
	}
	best, bestScore := "", limit*1000+1000
	consider := func(k string, count int) {
		if len(k) < 4 {
			return
		}
		if d := distance(w, k, limit); d <= limit {
			if score := d*1000 - min(count, 999); score < bestScore || score == bestScore && k < best {
				best, bestScore = k, score
			}
		}
	}
	for k := range dateWords {
		consider(k, 500)
	}
	for k, n := range known {
		consider(k, n)
	}
	if best == "" {
		return w, dateWord{}, false
	}
	q.Fixed = append(q.Fixed, best)
	d, ok := dateWords[best]
	return best, d, ok
}

// vocabulary counts the words she might search for.
func (s *Store) vocabulary(sources []Source) map[string]int {
	out, _ := s.words.get(s, func() (map[string]int, error) {
		words := map[string]int{}
		var last int64
		if err := s.db.QueryRow("SELECT COALESCE(MAX(id),0) FROM photos").Scan(&last); err != nil {
			return nil, err
		}
		for from := int64(0); from < last; from += 20000 {
			var lines sql.NullString
			if err := s.db.QueryRow("SELECT group_concat(words, ' ') FROM photos WHERE copies>0 AND id>? AND id<=?", from, from+20000).Scan(&lines); err != nil {
				return nil, err
			}
			for w := range strings.FieldsSeq(lines.String) {
				if !unicode.IsDigit(rune(w[0])) {
					words[w]++
				}
			}
		}
		for _, x := range sources {
			for _, w := range strings.Fields(addWords("", x.Name, x.Label, x.KeptIn, x.Colour)) {
				words[w]++
			}
		}
		return words, nil
	})
	return out
}

// distance is Levenshtein with swapped neighbours counting once, giving up past limit.
func distance(a, b string, limit int) int {
	x, y := []rune(a), []rune(b)
	if d := len(x) - len(y); d > limit || -d > limit {
		return limit + 1
	}
	var prev2 []int
	prev := make([]int, len(y)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(x); i++ {
		cur := make([]int, len(y)+1)
		cur[0] = i
		for j := 1; j <= len(y); j++ {
			cost := 1
			if x[i-1] == y[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && x[i-1] == y[j-2] && x[i-2] == y[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev = prev, cur
	}
	return prev[len(y)]
}

// Search returns every matching photo, newest first.
func (s *Store) Search(q Query) ([]int64, error) {
	// Sorting here is much quicker than asking the database to.
	var rows sql.NullString
	if err := s.db.QueryRow("SELECT group_concat(taken||char(31)||id, char(30)) FROM photos WHERE "+strings.Join(q.where, " AND "), q.args...).Scan(&rows); err != nil || rows.String == "" {
		return nil, err
	}
	type hit struct {
		taken string
		id    int64
	}
	hits := make([]hit, 0, strings.Count(rows.String, rowSep)+1)
	for r := range strings.SplitSeq(rows.String, rowSep) {
		taken, id, _ := strings.Cut(r, fieldSep)
		hits = append(hits, hit{taken, atoi(id)})
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(strings.Compare(b.taken, a.taken), cmp.Compare(b.id, a.id))
	})
	ids := make([]int64, len(hits))
	for i, h := range hits {
		ids[i] = h.id
	}
	return ids, nil
}

// SearchImmich keeps the photos from Immich's guesses that we know about and
// that fit the facts asked for, in Immich's order of likeness.
func (s *Store) SearchImmich(q Query, assets []string) ([]int64, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query("SELECT id, immich_id FROM photos WHERE immich_id<>'' AND "+strings.Join(q.strict, " AND "), q.sargs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ours := map[string]int64{}
	for rows.Next() {
		var id int64
		var asset string
		if err := rows.Scan(&id, &asset); err != nil {
			return nil, err
		}
		ours[asset] = id
	}
	var out []int64
	for _, a := range assets {
		if id, ok := ours[a]; ok {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

func (s *Store) isPerson(w string) bool {
	var n int
	return s.db.QueryRow("SELECT 1 FROM photos WHERE ' '||LOWER(people) LIKE ? LIMIT 1", "% "+w+"%").Scan(&n) == nil
}
