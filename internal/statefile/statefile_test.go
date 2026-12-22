package statefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "data.json")

	type sample struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}

	if err := WriteJSON(path, sample{Name: "alpha", Count: 1}, 0o750, 0o640); err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	want := "{\n  \"name\": \"alpha\",\n  \"count\": 1\n}\n"
	if string(got) != want {
		t.Fatalf("content = %q, want %q", string(got), want)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat(dir) error = %v", err)
	}
	if dirInfo.Mode().Perm() != 0o750 {
		t.Errorf("dir mode = %#o, want 0750", dirInfo.Mode().Perm())
	}

	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(file) error = %v", err)
	}
	if fileInfo.Mode().Perm() != 0o640 {
		t.Errorf("file mode = %#o, want 0640", fileInfo.Mode().Perm())
	}

	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("temp file still exists: err = %v", err)
	}

	// Replacing an existing file updates its content and preserves its mode.
	if err := WriteJSON(path, sample{Name: "beta", Count: 2}, 0o750, 0o640); err != nil {
		t.Fatalf("WriteJSON(replace) error = %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(replace) error = %v", err)
	}
	wantReplaced := "{\n  \"name\": \"beta\",\n  \"count\": 2\n}\n"
	if string(got) != wantReplaced {
		t.Fatalf("replaced content = %q, want %q", string(got), wantReplaced)
	}
}

func TestWriteJSONModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	path := filepath.Join(dir, "state.json")

	if err := WriteJSON(path, []string{"a"}, 0o700, 0o600); err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat(dir) error = %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %#o, want 0700", dirInfo.Mode().Perm())
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(file) error = %v", err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %#o, want 0600", fileInfo.Mode().Perm())
	}
}

func TestWriteJSONFailedSaveLeavesOldFileIntact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	original := "{\n  \"ok\": true\n}\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	// Marshal failure must not touch the existing file.
	if err := WriteJSON(path, make(chan int), 0o700, 0o600); err == nil {
		t.Fatal("WriteJSON(chan) succeeded, want error")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("after marshal failure, content = %q, want %q", string(got), original)
	}

	// Temp-file write failure (e.g. .tmp is a directory) must leave the existing file intact.
	if err := os.Mkdir(path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(path, map[string]bool{"ok": false}, 0o700, 0o600); err == nil {
		t.Fatal("WriteJSON() with directory at .tmp succeeded, want error")
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("after temp write failure, content = %q, want %q", string(got), original)
	}
}
