package harness

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// agyDefaultEffort is the effort level of a short name that has none.
const agyDefaultEffort = "medium"

// agyModelID matches a model ID, so other text that agy models may print
// isn't taken for one, and an ID is never read as a flag.
var agyModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// IsShortAgyModel reports whether model could be a name without its version,
// such as claude-opus-high, which agy itself doesn't know. A name with a digit
// has its version, and one with a space or parentheses is a display name.
func IsShortAgyModel(model string) bool {
	return model != "" && !strings.ContainsAny(model, "0123456789 ()")
}

// ResolveAgyModel returns the model that name stands for in list, the output
// of agy models: one model per line, an ID and then a display name. An exact ID
// or display name is returned as it is. Otherwise it's the ID of the highest
// version whose other parts are name's, at medium effort when name has no
// effort level, or without one when the family has no medium. It fails when no
// model matches.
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
	// What an effort level is isn't known here, so a name that has one is
	// also tried with medium added, which matches nothing.
	for _, family := range []string{name + "-" + agyDefaultEffort, name} {
		if id := newestAgyModel(family, ids); id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("no model that agy lists matches %q: run agy models to see their names", name)
}

// newestAgyModel returns the ID with the highest version among those that are
// family once their version is left out, or "" when there's none.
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

// splitAgyModel splits an ID such as claude-opus-5-5-high into its family,
// claude-opus-high, and its version, 5 and 5.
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

// versionNumbers returns the numbers of part, such as 5 or 5.10, and false
// when it holds anything else.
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
