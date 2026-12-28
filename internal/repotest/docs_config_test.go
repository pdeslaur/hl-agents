package repotest

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/interpreter/embed"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/cue/parser"
	"github.com/pdeslaur/hl"
	agents "github.com/pdeslaur/hl-agents"
	_ "github.com/pdeslaur/hl-agents/modules/agent"
	_ "github.com/pdeslaur/hl-agents/modules/fleet"
	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
)

var (
	docFieldRow  = regexp.MustCompile("^\\| `([^`]+)`")
	docSchemaDef = regexp.MustCompile("^`(#\\w+)`$")
)

// TestDocsOptions compares the tables in Reference with the CUE schema.
func TestDocsOptions(t *testing.T) {
	for _, msg := range checkDocsOptions(os.DirFS("../../docs/content/reference"), schemaOptions(t)) {
		t.Error(msg)
	}
}

func TestCheckDocsOptions(t *testing.T) {
	schema := map[string][]string{"#Agent": {"repos", "ttl"}}
	const table = "| Field | Type |\n|---|---|\n"
	tests := map[string]struct {
		page string
		want string
	}{
		"every option":            {page: "## `#Agent`\n\n" + table + "| `repos` | list |\n| `ttl` | string |\n"},
		"two tables":              {page: "## `#Agent`\n\n" + table + "| `repos` | list |\n\nMore:\n\n" + table + "| `ttl` | string |\n"},
		"other tables":            {page: "## `#Agent`\n\n" + table + "| `repos` | list |\n| `ttl` | string |\n\n| Plan |\n|---|\n| `claude` |\n\n## Request\n\n" + table + "| `repo` | string |\n"},
		"option without an entry": {page: "## `#Agent`\n\n" + table + "| `repos` | list |\n", want: "option `ttl` of `#Agent` has no entry"},
		"entry without an option": {page: "## `#Agent`\n\n" + table + "| `repos` | list |\n| `ttl` | string |\n| `cli` | string |\n", want: "agent.md:7: `#Agent` has no option `cli`"},
		"removed definition":      {page: "## `#Agent`\n\n" + table + "| `repos` | list |\n| `ttl` | string |\n\n## `#Gone`\n", want: "agent.md:8: the schema has no `#Gone`"},
		"entry in another table":  {page: "## `#Agent`\n\n" + table + "| `repos` | list |\n\n### More\n\n" + table + "| `ttl` | string |\n", want: "option `ttl` of `#Agent` has no entry"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			wantDocErrors(t, checkDocsOptions(fstest.MapFS{"agent.md": {Data: []byte(tc.page)}}, schema), tc.want)
		})
	}
}

// checkDocsOptions compares the Field tables below each heading in schema with its options.
func checkDocsOptions(reference fs.FS, schema map[string][]string) []string {
	pages, err := readDocPages(reference)
	if err != nil {
		return []string{err.Error()}
	}
	var errs []string
	documented := make(map[string]bool) // "heading.option"
	for _, page := range pages {
		var heading string
		inTable := false
		for _, line := range page.lines {
			if m := docHeading.FindStringSubmatch(line.text); m != nil {
				heading, inTable = m[1], false
				if def := docSchemaDef.FindStringSubmatch(heading); def != nil {
					heading = def[1]
					if _, ok := schema[heading]; !ok {
						errs = append(errs, fmt.Sprintf("docs/content/reference/%s:%d: the schema has no `%s`", page.path, line.number, heading))
					}
				}
				continue
			}
			options, ok := schema[heading]
			if !ok {
				continue
			}
			if strings.HasPrefix(line.text, "| Field |") {
				inTable = true
			} else if !strings.HasPrefix(line.text, "|") {
				inTable = false
			}
			m := docFieldRow.FindStringSubmatch(line.text)
			if !inTable || m == nil {
				continue
			}
			documented[heading+"."+m[1]] = true
			if !slices.Contains(options, m[1]) {
				errs = append(errs, fmt.Sprintf("docs/content/reference/%s:%d: `%s` has no option `%s`", page.path, line.number, heading, m[1]))
			}
		}
	}
	for _, heading := range slices.Sorted(maps.Keys(schema)) {
		for _, option := range schema[heading] {
			if !documented[heading+"."+option] {
				errs = append(errs, fmt.Sprintf("option `%s` of `%s` has no entry in docs/content/reference", option, heading))
			}
		}
	}
	return errs
}

// schemaOptions returns the options that a spec can set, by the Reference heading that lists them.
func schemaOptions(t *testing.T) map[string][]string {
	t.Helper()
	dir := cueModule(t)
	fleet := loadCUE(t, dir, "github.com/pdeslaur/hl-agents/modules/fleet")
	agent := loadCUE(t, dir, "github.com/pdeslaur/hl-agents/modules/agent")
	schema := loadCUE(t, dir, "github.com/pdeslaur/hl/schema")

	options := map[string][]string{
		"Artifacts": optionNames(t, schema.LookupPath(cue.ParsePath("#Artifact"))),
	}
	defs, err := fleet.Fields(cue.Definitions(true))
	if err != nil {
		t.Fatal(err)
	}
	for defs.Next() {
		options[defs.Selector().String()] = optionNames(t, defs.Value())
	}
	// hl sets name, and module can't change.
	fixed := func(name string) bool { return name == "module" || name == "name" }
	options["#Fleet"] = slices.DeleteFunc(options["#Fleet"], fixed)
	options["Deploy an agent on its own"] = slices.DeleteFunc(
		optionNames(t, agent.LookupPath(cue.ParsePath("#Agent"))),
		func(name string) bool { return fixed(name) || slices.Contains(options["#Agent"], name) },
	)
	return options
}

func optionNames(t *testing.T, def cue.Value) []string {
	t.Helper()
	// A disjunction has no fields of its own, so read those of each branch.
	if op, branches := def.Expr(); op == cue.OrOp {
		var names []string
		for _, branch := range branches {
			names = append(names, optionNames(t, branch)...)
		}
		return names
	}
	fields, err := def.Fields(cue.Optional(true))
	if err != nil {
		t.Fatalf("reading the options of %s: %v", def.Path(), err)
	}
	var names []string
	for fields.Next() {
		names = append(names, fields.Selector().Unquoted())
	}
	return names
}

// TestDocsExamples checks the CUE examples as hl check does.
func TestDocsExamples(t *testing.T) {
	for _, msg := range checkDocsExamples(t, os.DirFS("../../docs/content")) {
		t.Error("docs/content/" + msg)
	}
}

func TestCheckDocsExamples(t *testing.T) {
	const (
		cli     = `clis: [{image: "ghcr.io/example/agent:latest"}]`
		imports = "package lab\n\nimport \"github.com/pdeslaur/hl-agents/modules/fleet\"\n\n"
	)
	tests := map[string]struct {
		info, code string
		want       string
	}{
		"fleet option":                    {code: "transcriptRetentionDays: 30"},
		"agent":                           {code: "agents: a: {\n\t" + cli + "\n}"},
		"reconciler":                      {code: `reconciler: githubIssues: label: "agent"`},
		"whole file":                      {code: imports + "hosts: srv01: modules: \"fleet\": fleet.#Fleet & {\n\tagents: a: {" + cli + "}\n}"},
		"partial example":                 {info: " {partial=true}", code: `agents: a: clis: [{model: "claude-opus"}]`},
		"another language":                {info: "-output", code: "not CUE"},
		"syntax error":                    {code: "agents: a: {\n\t" + cli + "\n\trepos: [\n}", want: "page.md:7: "},
		"misspelled option":               {code: "agents: a: {\n\t" + cli + "\n\trepo: []\n}", want: "page.md:6: "},
		"misspelled option, partial":      {info: " {partial=true}", code: "agents: a: clis: [{\n\tmodle: \"claude-opus\"\n}]", want: "page.md:5: "},
		"misspelled option in whole file": {code: imports + "hosts: srv01: modules: \"fleet\": fleet.#Fleet & {\n\tagnets: {}\n}", want: "page.md:9: "},
		"misspelled top-level field":      {code: "package lab\n\nworkload: {}", want: "page.md:6: "},
		"unknown first field":             {code: "agnets: {}", want: "page.md:4: "},
		"wrong type":                      {code: "agents: a: {\n\t" + cli + "\n\tdailyAttempts: \"4\"\n}", want: "page.md:6: "},
		"missing option":                  {code: `agents: a: clis: [{model: "claude-opus"}]`, want: "page.md:"},
		"broken prompt template":          {code: `prompt: "Fix {{.Issue.Number"`, want: "page.md:3: "},
		"agy with -i":                     {code: `agents: a: clis: [{image: "ghcr.io/example/agent:latest", cli: "agy", command: ["agy", "-i"]}]`, want: "page.md:3: "},
		"broken workload":                 {code: `workloads: a: agent.#Agent & {host: "srv01", ` + cli + `, prompt: "{{"}`, want: "page.md:3: "},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			page := "# Title\n\n```cue" + tc.info + "\n" + tc.code + "\n```\n"
			wantDocErrors(t, checkDocsExamples(t, fstest.MapFS{"page.md": {Data: []byte(page)}}), tc.want)
		})
	}
}

func checkDocsExamples(t *testing.T, content fs.FS) []string {
	t.Helper()
	pages, err := readDocPages(content)
	if err != nil {
		return []string{err.Error()}
	}
	dir := cueModule(t)
	lab := loadCUE(t, dir, "github.com/pdeslaur/hl").LookupPath(cue.ParsePath("#Lab"))
	var errs []string
	for _, page := range pages {
		for _, block := range page.blocks {
			lang, attrs, _ := strings.Cut(block.info, " ")
			if lang != "cue" {
				continue
			}
			if err := checkExample(t, dir, lab, block, attrs == "{partial=true}"); err != nil {
				errs = append(errs, fmt.Sprintf("%s:%d: %v", page.path, exampleLine(err, block.line), err))
			}
		}
	}
	return errs
}

const exampleFile = "example.cue"

// exampleLine returns the line of err in the page, or fallback when err has none there.
func exampleLine(err error, fallback int) int {
	for _, e := range errors.Errors(err) {
		for _, pos := range errors.Positions(e) {
			if filepath.Base(pos.Filename()) == exampleFile && pos.Line() > fallback {
				return pos.Line()
			}
		}
	}
	return fallback
}

// exampleHost completes examples that leave out the lab and its host.
const exampleHost = `package lab

import (
	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl/schema"
)

hl.#Lab

hosts: srv01: {
	platform: schema.#MicroOS & {arch: "amd64"}
	ssh: host: "srv01.example.com"
}
`

func checkExample(t *testing.T, module string, lab cue.Value, block docBlock, partial bool) error {
	t.Helper()
	src, err := exampleSource(block)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(module, "example")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		exampleFile: {Data: []byte(src)},
		// "Add skills" embeds the files in this folder.
		"skills/issue-format/SKILL.md": {Data: []byte("Start with one sentence that states the problem.\n")},
	}
	if !strings.Contains(block.code, "hl.#Lab") {
		files["host.cue"] = &fstest.MapFile{Data: []byte(exampleHost)}
	}
	if err := os.CopyFS(dir, files); err != nil {
		t.Fatal(err)
	}

	v, err := buildCUE(dir, ".")
	if err != nil {
		return err
	}
	if err := v.Validate(cue.Concrete(!partial)); err != nil {
		return err
	}
	// CUE lets a spec that embeds hl.#Lab add fields, but hl rejects them.
	fields, err := v.Fields()
	if err != nil {
		return err
	}
	for fields.Next() {
		if !lab.Allows(fields.Selector()) {
			return errors.Newf(fields.Value().Pos(), "%s: field not allowed", fields.Selector())
		}
	}
	if partial {
		return nil
	}
	return renderExample(v)
}

// exampleSource wraps a fragment in the fields around it. Each line keeps its number in the page.
func exampleSource(block docBlock) (string, error) {
	above := strings.Repeat("\n", block.line-1)
	f, err := parser.ParseFile(exampleFile, above+"\n"+block.code)
	if err != nil {
		return "", err
	}
	if f.PackageName() != "" {
		return above + "\n" + block.code, nil
	}

	const (
		agentImport = `package lab, import "github.com/pdeslaur/hl-agents/modules/agent", `
		fleetImport = `package lab, import "github.com/pdeslaur/hl-agents/modules/fleet", `
		fleetOpen   = fleetImport + `hosts: srv01: modules: "fleet": fleet.#Fleet & {`
	)
	var first string
	for _, decl := range f.Decls {
		if field, ok := decl.(*ast.Field); ok {
			first, _, _ = ast.LabelName(field.Label)
			break
		}
	}
	var open, end string
	switch first {
	case "workloads":
		open = agentImport
	case "modules":
		open, end = fleetImport+`hosts: srv01: {`, "}"
	case "reconciler", "prompt":
		open = fleetOpen + `sources: github: observerIdentity: "hl-agents-reader", agents: "example": {clis: [{image: "ghcr.io/example/agent:latest"}], prompt: *"Work." | string, `
		end = "}}"
	default:
		open, end = fleetOpen, "}"
	}
	return above + open + "\n" + block.code + end + "\n", nil
}

// renderExample runs the checks that the modules make in Go.
func renderExample(v cue.Value) error {
	var spec struct {
		Hosts map[string]struct {
			Platform bundle.Platform            `json:"platform"`
			Modules  map[string]json.RawMessage `json:"modules"`
		} `json:"hosts"`
		Workloads map[string]json.RawMessage `json:"workloads"`
	}
	raw, err := v.MarshalJSON()
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	render := func(host, name string, options json.RawMessage) error {
		m, err := modules.Decode(options)
		if err != nil {
			return err
		}
		h := modules.Host{Name: host, Platform: spec.Hosts[host].Platform}
		b := modules.NewBuilder(&bundle.Bundle{Host: host, Scope: name}, name, map[string]string{})
		if err := m.Render(h, b); err != nil {
			return err
		}
		return b.Err()
	}
	for host, h := range spec.Hosts {
		for name, options := range h.Modules {
			if err := render(host, name, options); err != nil {
				return err
			}
		}
	}
	for name, options := range spec.Workloads {
		var w struct {
			Host string `json:"host"`
		}
		if err := json.Unmarshal(options, &w); err != nil {
			return err
		}
		if err := render(w.Host, name, options); err != nil {
			return err
		}
	}
	return nil
}

// cueModule returns the folder of a CUE module that can import hl and hl-agents without a registry.
func cueModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pkg := filepath.Join(dir, "cue.mod", "pkg", "github.com", "pdeslaur")
	if err := os.CopyFS(filepath.Join(pkg, "hl"), hl.CUE); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(pkg, "hl-agents"), agents.CUE); err != nil {
		t.Fatal(err)
	}
	mod := "module: \"example.com/test\"\nlanguage: version: \"v0.17.0\"\n"
	if err := os.WriteFile(filepath.Join(dir, "cue.mod", "module.cue"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func loadCUE(t *testing.T, dir, pkg string) cue.Value {
	t.Helper()
	v, err := buildCUE(dir, pkg)
	if err != nil {
		t.Fatalf("loading %s: %v", pkg, err)
	}
	return v
}

func buildCUE(dir, pkg string) (cue.Value, error) {
	inst := load.Instances([]string{pkg}, &load.Config{Dir: dir})[0]
	if inst.Err != nil {
		return cue.Value{}, inst.Err
	}
	v := cuecontext.New(cuecontext.WithInjection(embed.New())).BuildInstance(inst)
	return v, v.Err()
}
