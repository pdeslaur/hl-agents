package repotest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestOnlyGitHubPackageCallsGitHub enforces the rule in AGENTS.md.
func TestOnlyGitHubPackageCallsGitHub(t *testing.T) {
	for _, msg := range checkGitHubAPIUse(os.DirFS("../..")) {
		t.Error(msg)
	}
}

func TestCheckGitHubAPIUse(t *testing.T) {
	const (
		imports = "package p\n\nimport gh \"github.com/google/go-github/v94/github\"\n"
		address = "package p\n\nconst u = \"https://API.github.com/repos\"\n"
	)
	tests := map[string]struct {
		file, src string
		want      string
	}{
		"import":                    {"internal/x/x.go", imports, "internal/x/x.go:3: imports github.com/google/go-github/v94/github"},
		"import in a test":          {"cmd/x/x_test.go", imports, "cmd/x/x_test.go:3: imports github.com/google/go-github/v94/github"},
		"address":                   {"x.go", address, "x.go:3: uses GitHub's API address"},
		"address in a raw string":   {"x.go", strings.ReplaceAll(address, `"`, "`"), "x.go:3: uses GitHub's API address"},
		"address in a test":         {"x_test.go", address, ""},
		"address in a comment":      {"x.go", "package p\n\n// See api.github.com.\n", ""},
		"import in github package":  {"internal/github/x.go", imports, ""},
		"address in github package": {"internal/github/x.go", address, ""},
		"similar package name":      {"internal/githubauth/x.go", imports, "internal/githubauth/x.go:3: imports"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := checkGitHubAPIUse(fstest.MapFS{tc.file: {Data: []byte(tc.src)}})
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("got %q, want no errors", got)
				}
				return
			}
			if len(got) != 1 || !strings.HasPrefix(got[0], tc.want) {
				t.Fatalf("got %q, want one error that starts with %q", got, tc.want)
			}
		})
	}
}

// checkGitHubAPIUse returns an error for each place outside internal/github that imports go-github or has GitHub's
// API address in a string. Tests can have the address, because allowed hosts and API responses contain it.
func checkGitHubAPIUse(repo fs.FS) []string {
	var errs []string
	err := fs.WalkDir(repo, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == "internal/github" || (p != "." && strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := fs.ReadFile(repo, p)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, p, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			if pkg, _ := strconv.Unquote(imp.Path.Value); strings.HasPrefix(pkg, "github.com/google/go-github/") {
				errs = append(errs, fmt.Sprintf("%s:%d: imports %s, which only internal/github can do", p, fset.Position(imp.Pos()).Line, pkg))
			}
		}
		if strings.HasSuffix(p, "_test.go") {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if ok && lit.Kind == token.STRING && strings.Contains(strings.ToLower(lit.Value), "api.github.com") {
				errs = append(errs, fmt.Sprintf("%s:%d: uses GitHub's API address, add a method to internal/github instead", p, fset.Position(lit.Pos()).Line))
			}
			return true
		})
		return nil
	})
	if err != nil {
		errs = append(errs, err.Error())
	}
	return errs
}
