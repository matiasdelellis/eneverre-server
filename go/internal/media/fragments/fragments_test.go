package fragments

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func box(typ string, payload int) []byte {
	b := make([]byte, 8+payload)
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	copy(b[4:], typ)
	return b
}

func TestComplete(t *testing.T) {
	init := append(box("ftyp", 8), box("moov", 100)...)
	frag := append(box("moof", 40), box("mdat", 200)...)
	good := append(append([]byte{}, init...), frag...)

	for name, tc := range map[string]struct {
		tail []byte
		want int
	}{
		"no tail":            {nil, len(good)},
		"whole fragment":     {frag, len(good) + len(frag)},
		"torn box header":    {frag[:5], len(good)},
		"torn moof":          {frag[:20], len(good)},
		"moof without mdat":  {frag[:48], len(good)},
		"torn mdat":          {frag[:len(frag)-1], len(good)},
		"zero-filled tail":   {make([]byte, 500), len(good)},
		"zeros after a moof": {append(append([]byte{}, frag[:48]...), make([]byte, 208)...), len(good)},
	} {
		data := append(append([]byte{}, good...), tc.tail...)
		r, err := Complete(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if r.Size() != int64(tc.want) {
			t.Errorf("%s: size = %d, want %d", name, r.Size(), tc.want)
		}
	}
}

type failingReader struct{}

func (failingReader) ReadAt([]byte, int64) (int, error) { return 0, errors.New("disk error") }

var _ io.ReaderAt = failingReader{}

// A failing disk is an error, not a short recording.
func TestCompleteReportsReadErrors(t *testing.T) {
	if _, err := Complete(failingReader{}, 1000); err == nil {
		t.Fatal("Complete succeeded, want the read error")
	}
}
