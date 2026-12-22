package untrusted

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadFile(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		got, err := ReadFile(filepath.Join(t.TempDir(), "missing.json"), 1024)
		if err != nil || got != nil {
			t.Fatalf("ReadFile() = %v, %v, want nil, nil", got, err)
		}
	})

	t.Run("valid regular file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "ok.txt")
		want := []byte("hello world\n")
		if err := os.WriteFile(p, want, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFile(p, 1024)
		if err != nil {
			t.Fatalf("ReadFile() err = %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("ReadFile() = %q, want %q", got, want)
		}
	})

	t.Run("exact maxSize", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "exact.txt")
		want := bytes.Repeat([]byte("a"), 16)
		if err := os.WriteFile(p, want, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFile(p, 16)
		if err != nil {
			t.Fatalf("ReadFile() err = %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("ReadFile() = %q, want %q", got, want)
		}
	})

	t.Run("too large", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "big.txt")
		if err := os.WriteFile(p, bytes.Repeat([]byte("a"), 17), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(p, 16); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ReadFile() err = %v, want ErrTooLarge", err)
		}
	})

	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "target.txt")
		if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "link.txt")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(link, 1024); !errors.Is(err, syscall.ELOOP) {
			t.Fatalf("ReadFile() err = %v, want ELOOP", err)
		}
	})

	t.Run("directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "subdir")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(dir, 1024); !errors.Is(err, ErrNotRegular) {
			t.Fatalf("ReadFile() err = %v, want ErrNotRegular", err)
		}
	})

	t.Run("fifo", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "pipe")
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Skip(err)
		}
		if _, err := ReadFile(p, 1024); !errors.Is(err, ErrNotRegular) {
			t.Fatalf("ReadFile() err = %v, want ErrNotRegular", err)
		}
	})

	t.Run("invalid utf-8", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "bad.txt")
		if err := os.WriteFile(p, []byte{0xff, 0xfe}, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(p, 1024); !errors.Is(err, ErrInvalidUTF8) {
			t.Fatalf("ReadFile() err = %v, want ErrInvalidUTF8", err)
		}
	})
}
