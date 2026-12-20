package usage

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRead(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	report := func(fiveHour, sevenDay time.Duration) string {
		return fmt.Sprintf(`{"rate_limits":{
			"five_hour":{"used_percentage":61.5,"resets_at":%d},
			"seven_day":{"used_percentage":22,"resets_at":%d}}}`,
			now.Add(fiveHour).Unix(), now.Add(sevenDay).Unix())
	}

	for _, tc := range []struct {
		name    string
		report  string
		want    []string
		wantErr bool
	}{
		{name: "both windows", report: report(time.Hour, 48*time.Hour), want: []string{"5-hour", "7-day"}},
		{name: "window that has reset", report: report(-time.Minute, 48*time.Hour), want: []string{"7-day"}},
		{name: "reset time too far away", report: report(time.Hour, 30*24*time.Hour), want: []string{"5-hour"}},
		{name: "no rate limits", report: `{"version":"2"}`},
		{name: "invalid JSON", report: `{`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, reportFile), []byte(tc.report), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := Read(dir, now)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Read() error = %v, wantErr %v", err, tc.wantErr)
			}
			var names []string
			for _, w := range got {
				names = append(names, w.Name)
			}
			if strings.Join(names, ",") != strings.Join(tc.want, ",") {
				t.Errorf("windows = %v, want %v", names, tc.want)
			}
		})
	}
}

func TestReadWithoutReport(t *testing.T) {
	got, err := Read(t.TempDir(), time.Now())
	if err != nil || got != nil {
		t.Fatalf("Read() = %v, %v, want nothing", got, err)
	}
}

func TestReadRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, reportFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, time.Now()); err == nil {
		t.Fatal("Read() followed a symlink")
	}
}

func TestArgs(t *testing.T) {
	if _, err := Args("other"); err == nil {
		t.Error("Args() accepted an unknown plan")
	}

	args, err := Args(PlanClaude)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != "--settings" {
		t.Fatalf("Args() = %v", args)
	}
	var settings struct {
		StatusLine struct{ Command string }
	}
	if err := json.Unmarshal([]byte(args[1]), &settings); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	run := func(input string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", strings.ReplaceAll(settings.StatusLine.Command, GuestDir, dir))
		cmd.Stdin = strings.NewReader(input)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("status line command: %v: %s", err, out)
		}
	}
	want := `{"rate_limits":{"five_hour":{"used_percentage":5}}}`
	run(want)
	run(`{"version":"2"}`)
	got, err := os.ReadFile(filepath.Join(dir, reportFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("report = %s, want %s", got, want)
	}
}

func TestWindowAllowed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	window := func(left time.Duration) Window {
		return Window{Name: "5-hour", Length: 5 * time.Hour, ResetsAt: now.Add(left)}
	}

	for _, tc := range []struct {
		name       string
		left       time.Duration
		maxPercent int
		want       float64
	}{
		{name: "right after the reset", left: 5 * time.Hour, maxPercent: 60, want: 60},
		{name: "halfway", left: 150 * time.Minute, maxPercent: 60, want: 80},
		{name: "near the reset, capped", left: 3 * time.Minute, maxPercent: 60, want: 95},
		{name: "reset already passed", left: -time.Minute, maxPercent: 60, want: 95},
		{name: "reset further than the window", left: 6 * time.Hour, maxPercent: 60, want: 60},
		{name: "maxPercent above the ceiling", left: time.Minute, maxPercent: 98, want: 98},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := window(tc.left).Allowed(tc.maxPercent, now); got != tc.want {
				t.Errorf("Allowed() = %v, want %v", got, tc.want)
			}
		})
	}
}
