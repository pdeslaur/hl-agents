package reconcile

import (
	"fmt"
	"path"
	"strings"
)

// CleanPathPattern returns pattern without slashes around it, and "." when that leaves nothing. "." is the whole
// repository.
func CleanPathPattern(pattern string) string {
	if c := strings.Trim(pattern, "/"); c != "" {
		return c
	}
	return "."
}

// MatchesPath reports whether file, or a folder that it's in, matches one of patterns. "*" doesn't cross a slash.
func MatchesPath(patterns []string, file string) (bool, error) {
	for _, pattern := range patterns {
		cleaned := CleanPathPattern(pattern)
		if cleaned == "." {
			return true, nil
		}
		for p := file; p != "."; p = path.Dir(p) {
			ok, err := path.Match(cleaned, p)
			if err != nil {
				return false, fmt.Errorf("invalid path pattern %q: %w", pattern, err)
			}
			if ok {
				return true, nil
			}
		}
	}
	return false, nil
}
