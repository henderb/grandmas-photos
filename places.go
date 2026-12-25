package main

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
)

// Towns of 5,000 people or more, from GeoNames (geonames.org, CC BY 4.0).
//
//go:embed data/places.tsv.gz
var placesGz []byte

type town struct {
	name     string
	lat, lon float64
	people   float64
}

var towns = sync.OnceValue(func() map[[2]int][]town {
	grid := map[[2]int][]town{}
	zr, err := gzip.NewReader(bytes.NewReader(placesGz))
	if err != nil {
		return grid
	}
	raw, _ := io.ReadAll(zr)
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 6 {
			continue
		}
		lat, _ := strconv.ParseFloat(f[3], 64)
		lon, _ := strconv.ParseFloat(f[4], 64)
		people, _ := strconv.ParseFloat(f[5], 64)
		parts := []string{f[0]}
		if f[1] != "" && f[1] != f[0] {
			parts = append(parts, f[1])
		}
		if f[2] != "" && f[2] != f[0] {
			parts = append(parts, f[2])
		}
		cell := [2]int{int(math.Floor(lat)), int(math.Floor(lon))}
		grid[cell] = append(grid[cell], town{strings.Join(parts, ", "), lat, lon, people})
	}
	return grid
})

// placeName names the nearest town, or "" out in the wilds. It works offline.
func placeName(lat, lon float64) string {
	best, bestKm := "", 60.0
	cy, cx := int(math.Floor(lat)), int(math.Floor(lon))
	for dy := -1; dy <= 1; dy++ {
		for dx := -2; dx <= 2; dx++ {
			for _, t := range towns()[[2]int{cy + dy, (cx+dx+540)%360 - 180}] {
				dLat := (t.lat - lat) * 111.2
				dLon := math.Mod(t.lon-lon+540, 360) - 180
				km := math.Hypot(dLat, dLon*111.2*math.Cos(lat*math.Pi/180))
				if km < bestKm {
					best, bestKm = t.name, km
				}
			}
		}
	}
	return best
}
