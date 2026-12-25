package main

import (
	"path"
	"regexp"
	"strings"
	"unicode"
)

// Words that cameras, phones and scanners put in file names.
var machineWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`img imgp image images dsc dscn dscf dsci sdc cimg dcp mvc mvi mov vid video
		pict pic pics picture photo scan scanned scn sam sany hpim kic gopr pano snapshot screenshot clip file page
		num number untitled copy edited edit pxl whatsapp signal received resized fullsizerender burst cover
		portrait night hdr collage inshot snapchat facebook messenger attachment download unnamed thumbnail dcim new`) {
		machineWords[w] = true
	}
}

// codes are the long jumbles that phones and websites use as names.
var codes = regexp.MustCompile(`\b[0-9a-f]*\d[0-9a-f]*\b|\b[0-9a-z]*\d[0-9a-z]{15,}\b|\b[0-9a-z]{16,}\d[0-9a-z]*\b`)

// givenName is a file's name if a person seems to have chosen it, or "".
func givenName(file string) string {
	base := path.Base(file)
	base = strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
	plain := codes.ReplaceAllString(strings.ToLower(strings.ReplaceAll(base, "_", " ")), " ")
	for _, w := range strings.FieldsFunc(plain, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if len([]rune(w)) >= 3 && !machineWords[w] {
			return base
		}
	}
	return ""
}

// bestCopy picks the copy whose name says the most.
func bestCopy(copies []Copy) (c Copy, given string) {
	for _, c := range copies {
		if n := givenName(c.Path); n != "" {
			return c, n
		}
	}
	if len(copies) > 0 {
		c = copies[0]
	}
	return c, ""
}
