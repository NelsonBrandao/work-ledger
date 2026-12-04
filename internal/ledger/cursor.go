package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

const CursorSchema = "work-ledger/cursor/v1"

const maxCursorNameLength = 128

var cursorNamePattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

type cursorFile struct {
	Schema string   `json:"schema"`
	IDs    []string `json:"ids"`
}

// ValidateCursorName accepts names that are safe as a single file name.
func ValidateCursorName(name string) error {
	if len(name) > maxCursorNameLength || !cursorNamePattern.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("cursor name %q is invalid: use up to %d letters, digits, '.', '_', ':' or '-'", name, maxCursorNameLength)
	}
	return nil
}

func (paths Paths) CursorPath(name string) string {
	return filepath.Join(paths.Cursors, name+".json")
}

// LoadCursor returns the task IDs a named cursor has already seen. A cursor
// that was never saved is empty.
func LoadCursor(paths Paths, name string) (map[string]bool, error) {
	if err := ValidateCursorName(name); err != nil {
		return nil, err
	}
	path := paths.CursorPath(name)
	contents, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var cursor cursorFile
	if err := json.Unmarshal(contents, &cursor); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if cursor.Schema != CursorSchema {
		return nil, fmt.Errorf("parse %s: schema must be %q, got %q", path, CursorSchema, cursor.Schema)
	}
	seen := make(map[string]bool, len(cursor.IDs))
	for _, id := range cursor.IDs {
		seen[id] = true
	}
	return seen, nil
}

func SaveCursor(paths Paths, name string, seen map[string]bool) error {
	if err := ValidateCursorName(name); err != nil {
		return err
	}
	if err := os.MkdirAll(paths.Cursors, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", paths.Cursors, err)
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	contents, err := json.Marshal(cursorFile{Schema: CursorSchema, IDs: ids})
	if err != nil {
		return fmt.Errorf("encode cursor %q: %w", name, err)
	}
	return writeFileAtomically(paths.CursorPath(name), append(contents, '\n'), 0o600)
}
