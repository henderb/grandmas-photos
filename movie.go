package main

import (
	"encoding/binary"
	"io"
	"time"
)

// movieDate reads when an MP4, MOV or 3GP video was filmed: the file is made of
// boxes, and the "mvhd" box inside "moov" says, in seconds since 1904.
func movieDate(f io.ReaderAt, size int64) time.Time {
	var find func(from, to int64, name string) (int64, int64)
	find = func(from, to int64, name string) (int64, int64) {
		for tries := 0; from+8 <= to && tries < 1000; tries++ {
			var h [16]byte
			n, _ := f.ReadAt(h[:], from)
			if n < 8 {
				return 0, 0
			}
			long, head := int64(binary.BigEndian.Uint32(h[:])), int64(8)
			switch long {
			case 0:
				long = to - from // the rest of the file
			case 1:
				if n < 16 {
					return 0, 0
				}
				long, head = int64(binary.BigEndian.Uint64(h[8:])), 16
			}
			if long < head || long > to-from {
				return 0, 0
			}
			if string(h[4:8]) == name {
				return from + head, from + long
			}
			from += long
		}
		return 0, 0
	}
	from, to := find(0, size, "moov")
	if to == 0 {
		return time.Time{}
	}
	if from, to = find(from, to, "mvhd"); to-from < 16 {
		return time.Time{}
	}
	var b [12]byte
	if _, err := f.ReadAt(b[:], from); err != nil {
		return time.Time{}
	}
	seconds := int64(binary.BigEndian.Uint32(b[4:]))
	if b[0] == 1 {
		seconds = int64(binary.BigEndian.Uint64(b[4:]))
	}
	const from1904 = 2082844800 // to 1970
	if seconds < from1904 || seconds > 1<<36 {
		return time.Time{}
	}
	if t := time.Unix(seconds-from1904, 0); t.Year() >= 1995 && plausible(t) {
		return t
	}
	return time.Time{} // a camera whose clock was never set
}
