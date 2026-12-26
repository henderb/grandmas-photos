package main

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// clue is one thing understood from what she typed: a year, a word, a stick.
type clue struct {
	kind   string // parts of the same kind are alternatives: "2015 or 2016"
	label  string
	cond   string
	args   []any
	fact   bool   // a plain fact, rather than something a picture might look like
	visual string // the word to try on a picture search
}

var (
	orWord = regexp.MustCompile(`(?i)(?:^|[\s,])or(?:[\s,]|$)`)
	// "Portland, OR" is a place, not a choice.
	oregon = regexp.MustCompile(`,\s*OR\b`)
	// These mark off what a choice has in common: "birds IN Portland or Seattle",
	// "dogs or cats AT the beach".
	joiner = regexp.MustCompile(`(?i)(?:^|\s)(?:at|in|on|with|from|during|near)\s`)
	// Asking for both kinds is asking for everything.
	everything = regexp.MustCompile(`(?i)\b(?:(?:photo|picture|pic|image)s?\s+(?:and|or|&)\s+(?:video|movie|film)s?|(?:video|movie|film)s?\s+(?:and|or|&)\s+(?:photo|picture|pic|image)s?)\b`)
)

// Parse turns plain words into conditions. Everything typed must match, except
// that "or" gives a choice.
func (s *Store) Parse(text string, sources []Source) Query {
	q := Query{where: []string{"copies>0"}, strict: []string{"copies>0"}}
	if strings.ContainsFunc(text, unicode.IsLower) {
		text = oregon.ReplaceAllString(text, " Oregon")
	}
	text = everything.ReplaceAllString(text, " ")
	pieces := []string{text}
	if orWord.MatchString(text) {
		// Twice, as in "a or b or c" two of them can share a space.
		text = orWord.ReplaceAllString(orWord.ReplaceAllString(text, " \x00 "), " \x00 ")
		pieces = strings.FieldsFunc(text, func(r rune) bool { return r == 0 || r == ',' }) // "Emma, Jack or Sue"
	}
	common := ""
	if n := len(pieces); n > 1 {
		with := 0
		for _, p := range pieces {
			if joiner.MatchString(p) {
				with++
			}
		}
		if first := joiner.FindAllStringIndex(pieces[0], -1); with == 1 && first != nil {
			at := first[len(first)-1]
			common, pieces[0] = pieces[0][:at[0]], pieces[0][at[1]:]
		} else if last := joiner.FindStringIndex(pieces[n-1]); with == 1 && last != nil {
			common, pieces[n-1] = pieces[n-1][last[1]:], pieces[n-1][:last[0]]
		}
	}
	var sides [][]clue
	for _, p := range pieces {
		// Someone halfway through typing "Emma or Jack" still sees Emma.
		if side := s.understand(p, sources, &q); len(side) > 0 {
			sides = append(sides, side)
		}
	}
	if len(sides) > 1 {
		q.either(sides)
	} else if len(sides) == 1 {
		q.all(sides[0])
	}
	q.all(s.understand(common, sources, &q))
	return q
}

func (q *Query) all(parts []clue) {
	for _, p := range parts {
		if p.fact {
			q.must(p.label, p.cond, p.args...)
		} else {
			q.and(p.label, p.cond, p.args...)
		}
		if p.visual != "" {
			q.Visual = append(q.Visual, p.visual)
		}
	}
}

// either allows any of the sides. What is said on only one side counts for all
// of them when they are otherwise the same kind of thing: "Emma or Jack 2015" is
// both of them in 2015, but "favorites or 2015" is all of either.
func (q *Query) either(sides [][]clue) {
	has := func(side []clue, kind string) bool {
		return slices.ContainsFunc(side, func(p clue) bool { return p.kind == kind })
	}
	alike := false
	for _, p := range sides[0] {
		alike = alike || !slices.ContainsFunc(sides, func(side []clue) bool { return !has(side, p.kind) })
	}
	var shared []clue
	if alike {
		// A kind that isn't on every side is shared, if just one side has it.
		count := map[string]int{}
		for _, side := range sides {
			seen := map[string]bool{}
			for _, p := range side {
				if !seen[p.kind] {
					seen[p.kind] = true
					count[p.kind]++
				}
			}
		}
		for i, side := range sides {
			sides[i] = slices.DeleteFunc(side, func(p clue) bool {
				if count[p.kind] == 1 {
					shared = append(shared, p)
					return true
				}
				return false
			})
		}
	}
	join := func(pick func(clue) bool) (string, []any, bool) {
		var all []string
		var args []any
		for _, side := range sides {
			var conds []string
			for _, p := range side {
				if pick(p) {
					conds = append(conds, "("+p.cond+")")
					args = append(args, p.args...)
				}
			}
			if len(conds) == 0 {
				return "", nil, false // this side allows anything
			}
			all = append(all, "("+strings.Join(conds, " AND ")+")")
		}
		return strings.Join(all, " OR "), args, true
	}
	var labels, looks []string
	for _, side := range sides {
		var label, look []string
		for _, p := range side {
			label = append(label, p.label)
			if p.visual != "" {
				look = append(look, p.visual)
			}
		}
		labels = append(labels, strings.Join(label, " + "))
		if len(look) > 0 {
			looks = append(looks, strings.Join(look, " "))
		}
	}
	cond, args, _ := join(func(clue) bool { return true })
	q.and(strings.Join(labels, " or "), cond, args...)
	if cond, args, ok := join(func(p clue) bool { return p.fact }); ok {
		q.strict = append(q.strict, "("+cond+")")
		q.sargs = append(q.sargs, args...)
	}
	if len(looks) > 0 {
		q.Visual = append(q.Visual, strings.Join(looks, " or "))
	}
	q.all(shared)
}

var oddPlurals = func() map[string]string {
	m := map[string]string{}
	for _, pair := range strings.Fields("man/men woman/women child/children grandchild/grandchildren foot/feet tooth/teeth goose/geese mouse/mice wife/wives leaf/leaves wolf/wolves knife/knives calf/calves loaf/loaves person/people") {
		one, many, _ := strings.Cut(pair, "/")
		m[one], m[many] = many, one
	}
	return m
}()

// otherForms gives the singular of a plural, and any plural that doesn't simply
// start with the word: search already finds "birds" from "bird". Some guesses
// aren't words at all, which does no harm.
func otherForms(w string) (out []string) {
	if o := oddPlurals[w]; o != "" {
		return []string{o}
	}
	n := len(w)
	if n < 4 {
		return nil
	}
	switch end := w[n-2:]; {
	case w[n-1] == 'y' && !strings.ContainsRune("aeiou", rune(w[n-2])):
		return []string{w[:n-1] + "ies"}
	case w[n-1] != 's' || end == "ss" || end == "us" || end == "is":
		return nil
	case strings.HasSuffix(w, "ies") && n > 4:
		return []string{w[:n-3] + "y", w[:n-1]}
	case end == "es" && (strings.ContainsRune("xszo", rune(w[n-3])) || strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes")):
		return []string{w[:n-2], w[:n-1]}
	}
	return []string{w[:n-1]}
}
