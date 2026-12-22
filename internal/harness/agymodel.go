package harness

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const agyDefaultEffort = "medium"

// agyModelID keeps other output of agy models from being taken for an ID, and an ID from being read as a flag.
var agyModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// IsShortAgyModel reports whether model could lack its version, such as claude-opus-high, which agy doesn't know.
// A digit means it has one, and a space or parentheses mean it's a display name.
func IsShortAgyModel(model string) bool {
	return model != "" && !strings.ContainsAny(model, "0123456789 ()")
}

// ResolveAgyModel returns the model that name stands for in list, the output of agy models. An exact ID or display
// name is returned as it is. Otherwise it's the highest version of that family, at medium effort when name has no
// effort level and the family has medium.
func ResolveAgyModel(name, list string) (string, error) {
	var ids []string
	for line := range strings.Lines(list) {
		fields := strings.Fields(line)
		if len(fields) == 0 || !agyModelID.MatchString(fields[0]) {
			continue
		}
		if strings.EqualFold(fields[0], name) || strings.EqualFold(strings.Join(fields[1:], " "), name) {
			return name, nil
		}
		ids = append(ids, fields[0])
	}
	// Effort levels aren't known here, so a name that has one is also tried with medium added, which matches nothing.
	for _, family := range []string{name + "-" + agyDefaultEffort, name} {
		if id := newestAgyModel(family, ids); id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("no model that agy lists matches %q: run agy models to see their names", name)
}

func newestAgyModel(family string, ids []string) string {
	var newest string
	var newestVersion []uint64
	for _, id := range ids {
		f, version := splitAgyModel(id)
		if !strings.EqualFold(f, family) {
			continue
		}
		if newest == "" || slices.Compare(version, newestVersion) > 0 {
			newest, newestVersion = id, version
		}
	}
	return newest
}

// splitAgyModel splits an ID such as claude-opus-5-5-high into claude-opus-high and versions 5 and 5.
func splitAgyModel(id string) (family string, version []uint64) {
	var rest []string
	for part := range strings.SplitSeq(id, "-") {
		if numbers, ok := versionNumbers(part); ok {
			version = append(version, numbers...)
		} else {
			rest = append(rest, part)
		}
	}
	return strings.Join(rest, "-"), version
}

func versionNumbers(part string) ([]uint64, bool) {
	var numbers []uint64
	for s := range strings.SplitSeq(part, ".") {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return nil, false
		}
		numbers = append(numbers, n)
	}
	return numbers, true
}
