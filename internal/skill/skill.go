// Package skill writes the skills an agent's config gives it, so they can be
// mounted read-only into the microVM where its CLI reads personal skills.
//
// A skill is a folder holding SKILL.md and, optionally, other text files.
// Skill and file names come from config and become paths, so only plain names
// are allowed. Each run gets its own copy, which a later apply can't change.
package skill

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// FileName is the file every skill must have.
const FileName = "SKILL.md"

// MaxSize is the most text one skill may hold, all its files together.
const MaxSize = 256 << 10

// Skills maps a skill's name to its files, by file name.
type Skills map[string]map[string]string

// plainName is a name that is safe as one path element and in podman's -v
// syntax: no separator, colon or comma, and no leading dot.
var plainName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

// CheckName rejects a skill or file name that isn't a plain name.
func CheckName(name string) error {
	if !plainName.MatchString(name) || strings.Contains(name, "..") || len(name) > 255 {
		return fmt.Errorf("%q is not a plain name: use letters, digits, '.', '_' and '-', not starting with '.' and without '..'", name)
	}
	return nil
}

// Check rejects skills with a name that isn't plain, without SKILL.md, or
// larger than MaxSize.
func Check(skills Skills) error {
	var errs []error
	for _, name := range sortedKeys(skills) {
		files := skills[name]
		if err := CheckName(name); err != nil {
			errs = append(errs, fmt.Errorf("skill %w", err))
			continue
		}
		if _, ok := files[FileName]; !ok {
			errs = append(errs, fmt.Errorf("skill %q has no %s", name, FileName))
		}
		size := 0
		for _, file := range sortedKeys(files) {
			if err := CheckName(file); err != nil {
				errs = append(errs, fmt.Errorf("skill %q: file %w", name, err))
			}
			size += len(files[file])
		}
		if size > MaxSize {
			errs = append(errs, fmt.Errorf("skill %q is %d bytes, more than the %d allowed", name, size, MaxSize))
		}
	}
	return errors.Join(errs...)
}

// Write checks skills and writes them to a new folder under root, one folder
// per skill, and returns it. The caller removes it once the run is over.
func Write(root, prefix string, skills Skills) (string, error) {
	if err := Check(skills); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(root, prefix)
	if err != nil {
		return "", err
	}
	for name, files := range skills {
		// Readable by any user in the guest; dir itself stays private.
		sd := filepath.Join(dir, name)
		if err := os.Mkdir(sd, 0o755); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
		for file, text := range files {
			if err := os.WriteFile(filepath.Join(sd, file), []byte(text), 0o644); err != nil {
				os.RemoveAll(dir)
				return "", err
			}
		}
	}
	return dir, nil
}

// Names returns the names of skills, sorted.
func Names(skills Skills) []string { return sortedKeys(skills) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
