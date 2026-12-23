package repotest

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestTriggersAreIndependent keeps each trigger readable on its own.
func TestTriggersAreIndependent(t *testing.T) {
	for _, msg := range checkTriggerImports(os.DirFS("../..")) {
		t.Error(msg)
	}
}

func TestCheckTriggerImports(t *testing.T) {
	const module = "github.com/pdeslaur/hl-agents/"
	tests := map[string]struct {
		file, imports string
		wantErr       bool
	}{
		"another trigger":             {"internal/reconcile/a/a.go", module + "internal/reconcile/b", true},
		"package in another trigger":  {"internal/reconcile/a/a.go", module + "internal/reconcile/b/c", true},
		"trigger with the same start": {"internal/reconcile/a/a.go", module + "internal/reconcile/ab", true},
		"dispatcher":                  {"internal/reconcile/a/a.go", module + "internal/dispatcher", true},
		"runner":                      {"internal/reconcile/a/a.go", module + "internal/runner", true},
		"in a test":                   {"internal/reconcile/a/a_test.go", module + "internal/runner", true},
		"in a nested package":         {"internal/reconcile/a/c/c.go", module + "internal/dispatcher", true},
		"parent":                      {"internal/reconcile/a/a.go", module + "internal/reconcile", false},
		"own nested package":          {"internal/reconcile/a/a.go", module + "internal/reconcile/a/c", false},
		"similar package name":        {"internal/reconcile/a/a.go", module + "internal/runnerstate", false},
		"other package":               {"internal/reconcile/a/a.go", module + "internal/github", false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			src := fmt.Sprintf("package p\n\nimport %q\n", tc.imports)
			got := checkTriggerImports(fstest.MapFS{tc.file: {Data: []byte(src)}})
			if !tc.wantErr {
				if len(got) != 0 {
					t.Fatalf("got %q, want no errors", got)
				}
				return
			}
			want := fmt.Sprintf("%s:3: imports %s", tc.file, tc.imports)
			if len(got) != 1 || !strings.HasPrefix(got[0], want) {
				t.Fatalf("got %q, want one error that starts with %q", got, want)
			}
		})
	}
}

// checkTriggerImports returns an error for each import of another trigger, the dispatcher or the runner in a
// trigger's folder, which is any folder in internal/reconcile.
func checkTriggerImports(repo fs.FS) []string {
	const triggers = "internal/reconcile/"
	var errs []string
	err := fs.WalkDir(repo, "internal/reconcile", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		trigger, _, inTrigger := strings.Cut(strings.TrimPrefix(p, triggers), "/")
		if d.IsDir() || !inTrigger || !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := fs.ReadFile(repo, p)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, p, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			pkg, _ := strconv.Unquote(imp.Path.Value)
			local, ok := strings.CutPrefix(pkg, "github.com/pdeslaur/hl-agents/")
			if !ok {
				continue
			}
			local += "/"
			other := strings.HasPrefix(local, triggers) && local != triggers && !strings.HasPrefix(local, triggers+trigger+"/")
			if other || strings.HasPrefix(local, "internal/dispatcher/") || strings.HasPrefix(local, "internal/runner/") {
				errs = append(errs, fmt.Sprintf("%s:%d: imports %s, but a trigger can't import another trigger, the dispatcher or the runner", p, fset.Position(imp.Pos()).Line, pkg))
			}
		}
		return nil
	})
	if err != nil {
		errs = append(errs, err.Error())
	}
	return errs
}
