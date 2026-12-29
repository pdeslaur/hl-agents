package transcript

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCreateMakesPrivateFolders(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state", "transcripts")
	r := NewRun(root, "issue-worker", "issue-18", time.Now())
	if err := Create(root, r); err != nil {
		t.Fatalf("Create: %v", err)
	}
	for _, dir := range []string{root, filepath.Dir(r.Dir), r.Dir} {
		st, err := os.Lstat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Errorf("%s mode = %v, want drwx------", dir, st.Mode())
		}
	}
	if err := Create(root, r); err == nil {
		t.Error("Create reused an existing run folder")
	}
}

func TestCreateTightensExistingFolders(t *testing.T) {
	root := filepath.Join(t.TempDir(), "transcripts")
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, filepath.Join(root, "a")} {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := Create(root, NewRun(root, "a", "x", time.Now())); err != nil {
		t.Fatalf("Create: %v", err)
	}
	for _, dir := range []string{root, filepath.Join(root, "a")} {
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Errorf("%s mode = %o, want 700", dir, st.Mode().Perm())
		}
	}
}

func TestCreateRefusesSymlinkedAgentFolder(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "transcripts")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	if err := Create(root, NewRun(root, "a", "x", time.Now())); err == nil {
		t.Error("Create followed a symlinked agent folder")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("Create wrote outside the root: %v", entries)
	}
}

func TestCreateRefusesFoldersOutsideLayout(t *testing.T) {
	for _, tc := range []struct{ name, dir string }{
		{"outside root", "sibling/a/run-id"},
		{"directly under root", "transcripts/run-id"},
		{"too deep", "transcripts/a/b/run-id"},
		{"traversal", "transcripts/a/../../outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			// filepath.Join would remove the "..".
			dir := base + "/" + tc.dir
			if err := Create(filepath.Join(base, "transcripts"), Run{ID: "run-id", Dir: dir}); err == nil {
				t.Errorf("Create %s returned no error, want one", dir)
			}
			entries, err := os.ReadDir(base)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("Create left %v behind, want nothing", entries)
			}
		})
	}
}

func TestCreateAcceptsRootWithTrailingSlash(t *testing.T) {
	root := filepath.Join(t.TempDir(), "transcripts") + "/"
	r := NewRun(root, "a", "x", time.Now())
	if err := Create(root, r); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := os.Stat(r.Dir); err != nil {
		t.Errorf("run folder is missing: %v", err)
	}
}

func TestRetriesGetSeparateFolders(t *testing.T) {
	root := t.TempDir()
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	seen := map[string]bool{}
	for range 20 {
		r := NewRun(root, "issue-worker", "issue-18", start)
		if seen[r.Dir] {
			continue // same random suffix; Create would refuse it
		}
		seen[r.Dir] = true
		if err := Create(root, r); err != nil {
			t.Fatalf("Create %s: %v", r.Dir, err)
		}
	}
	if len(seen) < 2 {
		t.Fatalf("runs started at the same time share a folder: %v", seen)
	}
}

func TestNamesAreSafe(t *testing.T) {
	root := "/state/transcripts"
	r := NewRun(root, "../evil agent", "../../x/y z", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if filepath.Dir(filepath.Dir(r.Dir)) != root {
		t.Errorf("Dir %s escapes %s", r.Dir, root)
	}
	if strings.ContainsAny(r.ID, "/ ") || !strings.HasPrefix(r.ID, "run") {
		t.Errorf("ID = %q", r.ID)
	}
	if !strings.Contains(r.ID, "_20260102T030405Z-") {
		t.Errorf("ID %q has no start time", r.ID)
	}
	name := ContainerName("../evil agent", r)
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-", c)) {
			t.Errorf("container name %q has %q", name, c)
		}
	}
	if got, ok := startTime(filepath.Base(r.Dir)); !ok || !got.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("startTime = %v, %v", got, ok)
	}
}

func TestPruneDeletesOnlyOldRuns(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	old := NewRun(root, "a", "issue-1", now.Add(-91*24*time.Hour))
	recent := NewRun(root, "a", "issue-2", now.Add(-89*24*time.Hour))
	running := NewRun(root, "b", "issue-3", now.Add(-100*24*time.Hour))
	for _, r := range []Run{old, recent, running} {
		if err := Create(root, r); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.Dir, "s.jsonl"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A folder hl-agentd didn't name is left alone.
	stray := filepath.Join(root, "a", "notes")
	if err := os.Mkdir(stray, 0o700); err != nil {
		t.Fatal(err)
	}

	removed, err := Prune(root, DefaultRetention, now, func(dir string) bool { return dir == running.Dir })
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if !slices.Equal(removed, []string{old.Dir}) {
		t.Errorf("removed = %v, want [%s]", removed, old.Dir)
	}
	for _, dir := range []string{recent.Dir, running.Dir, stray} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s was deleted: %v", dir, err)
		}
	}
	if _, err := os.Stat(old.Dir); !os.IsNotExist(err) {
		t.Errorf("%s survived: %v", old.Dir, err)
	}
}

func TestPruneDoesNotFollowSymlinks(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "transcripts")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "sub", "keep.txt")
	if err := os.WriteFile(secret, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	r := NewRun(root, "a", "issue-1", now.AddDate(-1, 0, 0))
	if err := Create(root, r); err != nil {
		t.Fatal(err)
	}
	// A guest could leave links out of its folder, and a folder that can't be deleted from.
	if err := os.Symlink(outside, filepath.Join(r.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(r.Dir, "file-link")); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(r.Dir, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "inner", "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(locked, "inner"), 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	// A symlink in place of an agent folder is skipped, not followed.
	oldOutside := NewRun(outside, "x", "issue-9", now.AddDate(-1, 0, 0))
	if err := Create(outside, oldOutside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "x"), filepath.Join(root, "linked-agent")); err != nil {
		t.Fatal(err)
	}

	removed, err := Prune(root, DefaultRetention, now, nil)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if !slices.Equal(removed, []string{r.Dir}) {
		t.Errorf("removed = %v, want [%s]", removed, r.Dir)
	}
	if _, err := os.Stat(r.Dir); !os.IsNotExist(err) {
		t.Errorf("run folder survived: %v", err)
	}
	for _, p := range []string{secret, oldOutside.Dir} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("Prune deleted %s outside the root: %v", p, err)
		}
	}
	st, err := os.Stat(filepath.Join(outside, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Errorf("Prune changed a mode outside the root: %o", st.Mode().Perm())
	}
}

func TestPruneIgnoresMissingRoot(t *testing.T) {
	removed, err := Prune(filepath.Join(t.TempDir(), "missing"), DefaultRetention, time.Now(), nil)
	if err != nil {
		t.Errorf("Prune of a missing root = %v, want no error", err)
	}
	if len(removed) != 0 {
		t.Errorf("removed = %v, want nothing", removed)
	}
}

func TestPruneReportsRootThatIsNotAFolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "transcripts")
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(root, DefaultRetention, time.Now(), nil); err == nil {
		t.Error("Prune of a regular file returned no error, want one")
	}
}

func TestSealRestoresModeWithoutFollowingSymlinks(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "run")
	if err := os.Mkdir(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := Seal(dir); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Errorf("mode = %o, want 700", st.Mode().Perm())
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := Seal(link); err == nil {
		t.Error("Seal followed a symlink")
	}
}

func TestContainerOf(t *testing.T) {
	name := ContainerName("dev", NewRun("", "dev", "issue_1", time.Now()))
	if !IsContainerName(name) || !ContainerOf(name, "dev", "issue_1") {
		t.Errorf("%q isn't seen as the run's container", name)
	}
	if ContainerOf(name, "dev", "issue") || ContainerOf(name, "de", "issue_1") {
		t.Errorf("%q is seen as another run's container", name)
	}
	for _, other := range []string{"hl-agents-proxy", "hl-agents_notes", "hl-agents_a_b", "other_" + name} {
		if IsContainerName(other) {
			t.Errorf("%q is seen as a run's container", other)
		}
	}
}
