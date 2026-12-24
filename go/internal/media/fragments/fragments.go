// Package fragments bounds a segment file to its complete fMP4 fragments.
//
// The recorder appends one moof+mdat pair at a time, so a power loss or a full
// disk can leave the last pair torn. Everything before it is good footage: the
// torn tail must be ignored, not make the whole file unreadable.
package fragments

import (
	"encoding/binary"
	"errors"
	"io"
)

// Complete returns a view of the segment that ends at its last complete
// fragment. The tail is dropped from the first box that is cut short, isn't
// a valid moof+mdat pair, or is garbage (a power loss can also leave a
// zero-filled tail). Only box headers are read. The view starts at offset 0,
// so box offsets are the same as in the file.
func Complete(r io.ReaderAt, size int64) (*io.SectionReader, error) {
	// ftyp + moov
	pos := int64(0)
	for _, want := range []string{"ftyp", "moov"} {
		typ, n, err := boxAt(r, pos, size)
		if err != nil {
			return nil, err
		}
		if typ != want {
			return io.NewSectionReader(r, 0, pos), nil
		}
		pos += n
	}

	for {
		typ, moof, err := boxAt(r, pos, size)
		if err != nil {
			return nil, err
		}
		if typ != "moof" {
			break
		}
		typ, mdat, err := boxAt(r, pos+moof, size)
		if err != nil {
			return nil, err
		}
		if typ != "mdat" {
			break
		}
		pos += moof + mdat
	}
	return io.NewSectionReader(r, 0, pos), nil
}

// boxAt reads the box header at pos. The type is empty when no whole box
// starts there; an error is a real read failure, never a short file.
func boxAt(r io.ReaderAt, pos, size int64) (string, int64, error) {
	if size-pos < 8 {
		return "", 0, nil
	}
	var h [8]byte
	if n, err := r.ReadAt(h[:], pos); n < len(h) {
		if errors.Is(err, io.EOF) {
			return "", 0, nil
		}
		return "", 0, err
	}
	n := int64(binary.BigEndian.Uint32(h[:4]))
	if n < 8 || n > size-pos {
		return "", 0, nil
	}
	return string(h[4:]), n, nil
}
