// Package untrusted reads files written by untrusted microVM guests.
package untrusted

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"unicode/utf8"
)

var (
	// ErrNotRegular is returned when the target path is not a regular file.
	ErrNotRegular = errors.New("not a regular file")
	// ErrTooLarge is returned when the file exceeds the caller's size limit.
	ErrTooLarge = errors.New("file is too large")
	// ErrInvalidUTF8 is returned when the file is not valid UTF-8.
	ErrInvalidUTF8 = errors.New("file is not valid UTF-8")
)

// ReadFile returns the content of the file an agent wrote at path, or nil when
// it does not exist. It refuses a symlink or anything else that isn't a
// regular file, a file larger than maxSize bytes, and one that isn't valid
// UTF-8.
func ReadFile(path string, maxSize int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}

	raw, err := io.ReadAll(io.LimitReader(f, int64(maxSize)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSize {
		return nil, ErrTooLarge
	}
	if !utf8.Valid(raw) {
		return nil, ErrInvalidUTF8
	}
	return raw, nil
}
