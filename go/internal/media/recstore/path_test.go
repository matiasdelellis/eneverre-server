package recstore

import (
	"testing"
	"time"
)

const testFormat = "/recordings/%path/%Y-%m-%d/%H/%Y-%m-%d_%H-%M-%S-%f%z"

func testTime() time.Time {
	// Fixed zone so %z round-trips through the parser's FixedZone.
	loc := time.FixedZone("test", -3*3600)
	return time.Date(2026, time.November, 19, 22, 5, 7, 123456000, loc)
}

func TestEncode(t *testing.T) {
	got := Path{Start: testTime(), Path: "front"}.Encode(testFormat)
	want := "/recordings/front/2026-11-19/22/2026-11-19_22-05-07-123456-0300"
	if got != want {
		t.Fatalf("Encode = %q, want %q", got, want)
	}
}

func TestDecodeRoundTrip(t *testing.T) {
	in := Path{Start: testTime(), Path: "front"}
	encoded := in.Encode(testFormat)

	var out Path
	if !out.Decode(testFormat, encoded) {
		t.Fatalf("Decode(%q) failed", encoded)
	}
	if out.Path != in.Path {
		t.Errorf("Path = %q, want %q", out.Path, in.Path)
	}
	if out.Start.UnixNano() != in.Start.UnixNano() {
		t.Errorf("Start = %v, want %v", out.Start, in.Start)
	}
}

func TestDecodeWithUnixSeconds(t *testing.T) {
	format := "/recordings/%path/%s"
	want := time.Unix(1_800_000_000, 0)

	var out Path
	if !out.Decode(format, "/recordings/front/1800000000") {
		t.Fatal("Decode with unix seconds failed")
	}
	if out.Path != "front" || out.Start.Unix() != want.Unix() {
		t.Errorf("got %+v, want path front at %d", out, want.Unix())
	}
}

func TestDecodeRejectsOtherShapes(t *testing.T) {
	cases := []string{
		"/recordings/front/2026-11-19", // no file segment
		"/other/front/2026-11-19/22/2026-11-19_22-05-07-123456-0300",
	}
	for _, in := range cases {
		var p Path
		if p.Decode(testFormat, in) {
			t.Errorf("Decode(%q) accepted a path outside the format", in)
		}
	}
}

func TestCommonPath(t *testing.T) {
	cases := map[string]string{
		"/var/lib/eneverre/recordings/%path/%Y-%m-%d/%H/file": "/var/lib/eneverre/recordings",
		"recordings/%path/file":                               "recordings",
		"/var/lib/eneverre/recordings/file":                   "/var/lib/eneverre/recordings",
		"file.mp4":                                            "",
	}
	for in, want := range cases {
		if got := CommonPath(in); got != want {
			t.Errorf("CommonPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCameraMatcherSeparatesSimilarIDs(t *testing.T) {
	match := CameraMatcher(testFormat, "cam")

	if !match(Path{Start: testTime(), Path: "cam"}.Encode(testFormat)) {
		t.Fatal("matcher rejected the camera's own segment")
	}
	if match(Path{Start: testTime(), Path: "cam-2"}.Encode(testFormat)) {
		t.Fatal("matcher accepted cam-2 for cam")
	}
	if match("/recordings/cam/notes.txt") {
		t.Fatal("matcher accepted a non-segment file")
	}
}

func TestSegmentMatcherOnlyAcceptsSegmentShapes(t *testing.T) {
	match := SegmentMatcher(testFormat)

	if !match(Path{Start: testTime(), Path: "cam"}.Encode(testFormat)) {
		t.Fatal("matcher rejected a valid segment")
	}
	if match("/recordings/cam/2026-11-19/22/unrelated.mp4") {
		t.Fatal("matcher accepted an unrelated .mp4 under the record root")
	}
	if match("/tmp/whatever.mp4") {
		t.Fatal("matcher accepted a file outside the record root")
	}
}
