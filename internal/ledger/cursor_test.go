package ledger

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCursorRoundTrip(t *testing.T) {
	t.Parallel()

	paths := NewPaths(filepath.Join(t.TempDir(), "ledger"))
	seen, err := LoadCursor(paths, "factory:intake")
	if err != nil {
		t.Fatalf("LoadCursor on a missing cursor: %v", err)
	}
	if len(seen) != 0 {
		t.Fatalf("missing cursor = %v, want empty", seen)
	}

	if err := SaveCursor(paths, "factory:intake", map[string]bool{"b": true, "a": true}); err != nil {
		t.Fatalf("SaveCursor: %v", err)
	}
	info, err := os.Stat(paths.CursorPath("factory:intake"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cursor mode = %v, want 0600", info.Mode().Perm())
	}
	seen, err = LoadCursor(paths, "factory:intake")
	if err != nil {
		t.Fatalf("LoadCursor: %v", err)
	}
	if len(seen) != 2 || !seen["a"] || !seen["b"] {
		t.Fatalf("loaded cursor = %v", seen)
	}
}

func TestValidateCursorName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"c", "factory.v2", "team:queue_1-a"} {
		if err := ValidateCursorName(name); err != nil {
			t.Errorf("ValidateCursorName(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "a/b", "../escape", `a\b`, "has space", "a\x00b"} {
		if err := ValidateCursorName(name); err == nil {
			t.Errorf("ValidateCursorName(%q) = nil, want an error", name)
		}
	}
}
