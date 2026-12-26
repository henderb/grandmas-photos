package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gen2brain/heic"
	"github.com/rwcarlsen/goexif/exif"
	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

var photoTypes = map[string]bool{".jpg": true, ".jpeg": true, ".jpe": true, ".jfif": true, ".png": true, ".gif": true, ".bmp": true, ".tif": true, ".tiff": true, ".webp": true, ".heic": true, ".heif": true}
var videoTypes = map[string]bool{".mp4": true, ".mov": true, ".m4v": true, ".avi": true, ".mpg": true, ".mpeg": true, ".wmv": true, ".3gp": true, ".mts": true, ".m2ts": true, ".mkv": true, ".webm": true}

func kindOf(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	switch {
	case photoTypes[ext]:
		return "photo"
	case videoTypes[ext]:
		return "video"
	}
	return ""
}

func isHEIC(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".heic" || ext == ".heif"
}

const (
	// One small picture is kept per photo, about 8 KB. With several hundred
	// thousand photos, anything bigger would fill her computer.
	thumbSize    = 320
	thumbQuality = 55
	wholeFile    = 64 << 20 // above this we fingerprint the size and both ends
	maxPixels    = 200_000_000
)

var errTooSmall = errors.New("too small to be a photo")

// Media is what we learn from reading one file.
type Media struct {
	Hash             string
	Original, Edited time.Time
	Scanned          time.Time // when a scanner made it, which isn't when it was taken
	Caption          string
	Lat, Lon         float64
	HasGPS           bool
	W, H             int
	Image            image.Image // upright; nil if it could not be decoded
}

func readMedia(path, kind string) (m Media, err error) {
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return m, err
	}
	if kind == "video" {
		m.Original = movieDate(f, info.Size())
	}
	if kind == "video" || info.Size() > wholeFile {
		if m.Hash, err = fingerprint(f, info.Size()); err != nil {
			return m, err
		}
		m.Image = shellThumbnail(path, thumbSize)
		if m.Image != nil {
			b := m.Image.Bounds()
			m.W, m.H = b.Dx(), b.Dy()
		}
		return m, nil
	}
	data, err := io.ReadAll(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return m, err
	}
	sum := sha256.Sum256(data)
	m.Hash = hex.EncodeToString(sum[:16])
	orientation := 1
	readExif(data, &m, &orientation)
	img, err := decode(data, isHEIC(path) || looksHEIC(data))
	if err != nil {
		// Windows may know a format we don't (or cope with a damaged file).
		if img = shellThumbnail(path, thumbSize); img != nil {
			orientation = 1
		} else {
			return m, nil
		}
	}
	b := img.Bounds()
	if b.Dx() < 200 && b.Dy() < 200 {
		return m, errTooSmall
	}
	m.Image = upright(shrink(roughly(img, thumbSize), thumbSize), orientation)
	m.W, m.H = b.Dx(), b.Dy()
	if orientation >= 5 {
		m.W, m.H = m.H, m.W
	}
	return m, nil
}

func fingerprint(f *os.File, size int64) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%d:", size)
	const end = 1 << 20
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, min(size, end))); err != nil {
		return "", err
	}
	if size > end {
		from := max(int64(end), size-end)
		if _, err := io.Copy(h, io.NewSectionReader(f, from, size-from)); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}

// looksHEIC spots iPhone photos that were renamed to .jpg.
func looksHEIC(data []byte) bool {
	return len(data) > 12 && string(data[4:8]) == "ftyp" && (string(data[8:11]) == "hei" || string(data[8:11]) == "hev" || string(data[8:12]) == "mif1")
}

// decode never panics on a damaged file; sticks have plenty of those.
func decode(data []byte, isHeic bool) (img image.Image, err error) {
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("damaged image: %v", r)
		}
	}()
	if isHeic {
		// Pinned to v0.4.9 on purpose: v0.5.0 scrambles colors, and from v0.6.0
		// the bundled decoder is AGPL. TestHEICColors guards the first.
		return heic.Decode(bytes.NewReader(data))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width*cfg.Height > maxPixels {
		return nil, errors.New("image is too large")
	}
	img, _, err = image.Decode(bytes.NewReader(data))
	return img, err
}

func readExif(data []byte, m *Media, orientation *int) {
	defer func() { recover() }() // the parser can trip over malformed tags
	var x *exif.Exif
	if looksHEIC(data) {
		// The decoder already turns HEIC upright, so leave orientation alone.
		orientation = new(int)
		x = heicExif(data)
	} else {
		var err error
		if x, err = exif.Decode(bytes.NewReader(data)); err != nil && exif.IsCriticalError(err) {
			return
		}
	}
	if x == nil {
		return
	}
	if tag, err := x.Get(exif.Orientation); err == nil {
		if v, err := tag.Int(0); err == nil && v >= 1 && v <= 8 {
			*orientation = v
		}
	}
	str := func(name exif.FieldName) string {
		tag, err := x.Get(name)
		if err != nil {
			return ""
		}
		v, _ := tag.StringVal()
		return strings.TrimSpace(strings.TrimRight(v, "\x00"))
	}
	when := func(name exif.FieldName) time.Time {
		t, _ := time.ParseInLocation("2006:01:02 15:04:05", str(name), time.Local)
		return t
	}
	m.Original, m.Edited = when(exif.DateTimeOriginal), when(exif.DateTime)
	if !m.Original.IsZero() && isScanner(str(exif.Make)+" "+str(exif.Model)+" "+str(exif.Software)) {
		m.Scanned, m.Edited, m.Original = m.Original, m.Original, time.Time{}
	}
	if lat, lon, err := x.LatLong(); err == nil && (lat != 0 || lon != 0) && lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 {
		m.Lat, m.Lon, m.HasGPS = lat, lon, true
	}
	// Many cameras fill the description with their own brand name.
	if d := str(exif.ImageDescription); d != "" && len(d) < 300 && !cameraNoise(d) {
		m.Caption = d
	}
}

var scanners = regexp.MustCompile(`scan|\bepson\b|officejet|deskjet|laserjet|\benvy\b|\bmfc-|\bm[gx]\d{3,4}\b`)

func isScanner(maker string) bool {
	maker = strings.ToLower(maker)
	return scanners.MatchString(maker) && !strings.Contains(maker, "photopc") // Epson's cameras
}

// heicExif finds the camera's notes inside a HEIC file. The word "Exif" also
// appears in the file's table of contents, so look for the notes' own header.
func heicExif(data []byte) *exif.Exif {
	for _, header := range []string{"MM\x00*", "II*\x00"} {
		for at, tries := 0, 0; tries < 20; tries++ {
			i := bytes.Index(data[at:], []byte(header))
			if i < 0 {
				break
			}
			at += i
			x, err := exif.Decode(bytes.NewReader(data[at:]))
			if x != nil && (err == nil || !exif.IsCriticalError(err)) {
				if _, err := x.Get(exif.DateTimeOriginal); err == nil {
					return x
				}
				if _, err := x.Get(exif.Make); err == nil {
					return x
				}
			}
			at += len(header)
		}
	}
	return nil
}

func cameraNoise(s string) bool {
	l := strings.ToLower(s)
	for _, w := range []string{"digital camera", "olympus", "sony dsc", "samsung", "default", "exif", "screenshot", "minolta", "kodak", "dcim", "nikon"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return !strings.ContainsAny(l, "aeiouy")
}

// roughly averages blocks of a big camera photo down to a bit over twice the
// size wanted, leaving shrink much less to do. Other kinds pass straight through.
func roughly(img image.Image, size int) image.Image {
	src, ok := img.(*image.YCbCr)
	if !ok {
		return img
	}
	b := src.Bounds()
	k := max(b.Dx(), b.Dy()) / (2 * size)
	if k < 2 || b.Dx() < k || b.Dy() < k {
		return img
	}
	out := image.NewYCbCr(image.Rect(0, 0, b.Dx()/k, b.Dy()/k), image.YCbCrSubsampleRatio444)
	for y := range b.Dy() / k {
		for x := range b.Dx() / k {
			var l, cb, cr int
			left, top := b.Min.X+x*k, b.Min.Y+y*k
			for j := range k {
				at := src.YOffset(left, top+j)
				for _, v := range src.Y[at : at+k] {
					l += int(v)
				}
			}
			// Color carries less detail, so four samples of it are plenty.
			for _, d := range [4][2]int{{0, 0}, {k / 2, 0}, {0, k / 2}, {k / 2, k / 2}} {
				at := src.COffset(left+d[0], top+d[1])
				cb += int(src.Cb[at])
				cr += int(src.Cr[at])
			}
			at := y*out.YStride + x
			out.Y[at], out.Cb[at], out.Cr[at] = uint8(l/(k*k)), uint8(cb/4), uint8(cr/4)
		}
	}
	return out
}

// shrink fits the image inside a square of the given size.
func shrink(img image.Image, size int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > size || h > size {
		if w >= h {
			w, h = size, max(1, h*size/w)
		} else {
			w, h = max(1, w*size/h), size
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(out, out.Bounds(), img, b.Min, draw.Over)
	} else {
		draw.BiLinear.Scale(out, out.Bounds(), img, b, draw.Over, nil)
	}
	return out
}

// upright applies the EXIF orientation.
func upright(img image.Image, o int) image.Image {
	src, ok := img.(*image.RGBA)
	if o <= 1 || o > 8 || !ok {
		return img
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			copy(dst.Pix[dst.PixOffset(dx, dy):][:4], src.Pix[src.PixOffset(x, y):][:4])
		}
	}
	return dst
}

func writeJPEG(path string, img image.Image, quality int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return err
	}
	tmp := path + ".part"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
