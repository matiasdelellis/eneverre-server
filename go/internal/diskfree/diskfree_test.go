package diskfree

import (
	"path/filepath"
	"testing"
)

func TestStatTByteConversions(t *testing.T) {
	unix := statT{bsize: 4096, blocks: 100, bavail: 40}
	if got := unix.availableBytes(); got != 40*4096 {
		t.Errorf("unix available = %d, want %d", got, 40*4096)
	}
	if got := unix.totalBytesFn(); got != 100*4096 {
		t.Errorf("unix total = %d, want %d", got, 100*4096)
	}

	win := statT{freeToCaller: 123, totalBytes: 456}
	if got := win.availableBytes(); got != 123 {
		t.Errorf("windows available = %d, want 123", got)
	}
	if got := win.totalBytesFn(); got != 456 {
		t.Errorf("windows total = %d, want 456", got)
	}

	// The platform-specific fields win when both are populated (only tests do
	// this; the real statFS fills one family or the other).
	mixed := statT{bsize: 4096, blocks: 100, bavail: 40, freeToCaller: 7, totalBytes: 9}
	if got := mixed.availableBytes(); got != 7 {
		t.Errorf("mixed available = %d, want the explicit byte figure 7", got)
	}
	if got := mixed.totalBytesFn(); got != 9 {
		t.Errorf("mixed total = %d, want the explicit byte figure 9", got)
	}
}

func TestAvailableAndTotalOnTempDir(t *testing.T) {
	dir := t.TempDir()

	avail, err := Available(dir)
	if err != nil {
		t.Fatalf("Available(%q): %v", dir, err)
	}
	total, err := Total(dir)
	if err != nil {
		t.Fatalf("Total(%q): %v", dir, err)
	}
	if total == 0 {
		t.Fatal("Total returned 0 for a real filesystem")
	}
	if avail > total {
		t.Errorf("Available (%d) > Total (%d)", avail, total)
	}
}

func TestMissingPathIsAnError(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "does-not-exist")
	if _, err := Available(missing); err == nil {
		t.Error("Available accepted a missing path")
	}
	if _, err := Total(missing); err == nil {
		t.Error("Total accepted a missing path")
	}
}
