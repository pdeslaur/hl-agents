package usage

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

func TestRead(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	report := func(fiveHour, sevenDay time.Duration) string {
		return fmt.Sprintf(`{"rate_limits":{
			"five_hour":{"used_percentage":61.5,"resets_at":%d},
			"seven_day":{"used_percentage":22,"resets_at":%d}}}`,
			now.Add(fiveHour).Unix(), now.Add(sevenDay).Unix())
	}
	fiveHour := Window{Name: "5-hour", Length: 5 * time.Hour, UsedPercent: 61.5, ResetsAt: now.Add(time.Hour)}
	sevenDay := Window{Name: "7-day", Length: 7 * 24 * time.Hour, UsedPercent: 22, ResetsAt: now.Add(48 * time.Hour)}

	for _, tc := range []struct {
		name    string
		report  string
		want    []Window
		wantErr bool
	}{
		{name: "both windows", report: report(time.Hour, 48*time.Hour), want: []Window{fiveHour, sevenDay}},
		{name: "window that has reset", report: report(-time.Minute, 48*time.Hour), want: []Window{sevenDay}},
		{name: "reset time too far away", report: report(time.Hour, 30*24*time.Hour), want: []Window{fiveHour}},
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
			if !slices.Equal(got, tc.want) {
				t.Errorf("Read() = %v, want %v", got, tc.want)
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

func TestStatusLineCommand(t *testing.T) {
	dir := t.TempDir()
	run := func(input string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", strings.ReplaceAll(StatusLineCommand, GuestDir, dir))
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

func TestParseGoogle(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	at := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	report := func(geminiReset, thirdPartyReset string) string {
		return fmt.Sprintf(`{"command":{"data":{"groups":[
			{"name":"Gemini Models","buckets":[
				{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.9,"reset_time":%q},
				{"id":"gemini-5h","window":"5h","remaining_fraction":0.25,"reset_time":%q}]},
			{"name":"Claude and GPT models","buckets":[
				{"id":"3p-weekly","window":"weekly","remaining_fraction":0.4,"reset_time":%q},
				{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`,
			at(72*time.Hour), geminiReset, thirdPartyReset)
	}
	ok := report(at(time.Hour), at(48*time.Hour))
	withDesc := fmt.Sprintf(`{"command":{"data":{"groups":[
		{"name":"Gemini Models","description":"Models within this group: Gemini Neon, Gemini Carbon, Gemini Helium, Gemini Hydrogen, Orchestrator (Neon), Orchestrator (Carbon), Future Model","buckets":[
			{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.9,"reset_time":%q},
			{"id":"gemini-5h","window":"5h","remaining_fraction":0.25,"reset_time":%q}]},
		{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[
			{"id":"3p-weekly","window":"weekly","remaining_fraction":0.4,"reset_time":%q},
			{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`,
		at(72*time.Hour), at(time.Hour), at(48*time.Hour))
	withBucket := func(bucket string) string {
		return fmt.Sprintf(`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[
			%s,
			{"window":"weekly","remaining_fraction":0.9,"reset_time":%q}]}]}}}`,
			bucket, at(72*time.Hour))
	}
	reset := at(time.Hour)
	geminiWeekly := Window{Name: "Gemini Models weekly", Length: 7 * 24 * time.Hour, UsedPercent: 10, ResetsAt: now.Add(72 * time.Hour)}
	geminiFiveHour := Window{Name: "Gemini Models 5-hour", Length: 5 * time.Hour, UsedPercent: 75, ResetsAt: now.Add(time.Hour)}
	thirdPartyWeekly := Window{Name: "Claude and GPT models weekly", Length: 7 * 24 * time.Hour, UsedPercent: 60, ResetsAt: now.Add(48 * time.Hour)}
	geminiFull, geminiUnused := geminiFiveHour, geminiFiveHour
	geminiFull.UsedPercent, geminiUnused.UsedPercent = 100, 0
	geminiWant := []Window{geminiWeekly, geminiFiveHour}
	thirdPartyWant := []Window{thirdPartyWeekly}

	for _, tc := range []struct {
		name    string
		report  string
		model   string
		want    []Window
		wantErr bool
	}{
		{name: "gemini model", report: ok, model: "gemini-3-pro", want: geminiWant},
		{name: "gemini-4-neon-medium without description", report: ok, model: "gemini-4-neon-medium", want: geminiWant},
		{name: "gemini-4-neon-medium with description", report: withDesc, model: "gemini-4-neon-medium", want: geminiWant},
		{name: "gemini-pro-orchestrator-neon without description", report: ok, model: "gemini-pro-orchestrator-neon", want: geminiWant},
		{name: "gemini-pro-orchestrator-neon with description", report: withDesc, model: "gemini-pro-orchestrator-neon", want: geminiWant},
		{name: "Orchestrator (Neon) without description", report: ok, model: "Orchestrator (Neon)", want: geminiWant},
		{name: "Orchestrator (Neon) with description", report: withDesc, model: "Orchestrator (Neon)", want: geminiWant},
		{name: "model matched only by description", report: withDesc, model: "Future Model", want: geminiWant},
		{name: "claude-opus-5-5-medium without description", report: ok, model: "claude-opus-5-5-medium", want: thirdPartyWant},
		{name: "claude-opus-5-5-medium with description", report: withDesc, model: "claude-opus-5-5-medium", want: thirdPartyWant},
		{name: "claude-sonnet-5-5-high without description", report: ok, model: "claude-sonnet-5-5-high", want: thirdPartyWant},
		{name: "claude-sonnet-5-5-high with description", report: withDesc, model: "claude-sonnet-5-5-high", want: thirdPartyWant},
		{name: "other model, missing reset time", report: ok, model: "claude-opus-5-5", want: thirdPartyWant},
		{name: "unknown model falls back to non-gemini group", report: withDesc, model: "unknown-model", want: thirdPartyWant},
		{name: "no model", report: ok, want: []Window{geminiWeekly, geminiFiveHour, thirdPartyWeekly}},
		{name: "reset in the past", report: report(at(-time.Minute), at(48*time.Hour)), model: "gemini-3-pro", want: []Window{geminiWeekly}},
		{name: "reset too far away", report: report(at(time.Hour), at(30*24*time.Hour)), model: "gpt-6"},
		{name: "missing remaining fraction", report: withBucket(fmt.Sprintf(`{"window":"5h","reset_time":%q}`, reset)), model: "gemini-3-pro", want: []Window{geminiWeekly}},
		{name: "unknown window", report: withBucket(fmt.Sprintf(`{"window":"daily","remaining_fraction":0.25,"reset_time":%q}`, reset)), model: "gemini-3-pro", want: []Window{geminiWeekly}},
		{name: "unreadable reset time", report: withBucket(`{"window":"5h","remaining_fraction":0.25,"reset_time":"tomorrow"}`), model: "gemini-3-pro", want: []Window{geminiWeekly}},
		{name: "remaining fraction below 0", report: withBucket(fmt.Sprintf(`{"window":"5h","remaining_fraction":-0.5,"reset_time":%q}`, reset)), model: "gemini-3-pro", want: []Window{geminiFull, geminiWeekly}},
		{name: "remaining fraction above 1", report: withBucket(fmt.Sprintf(`{"window":"5h","remaining_fraction":1.5,"reset_time":%q}`, reset)), model: "gemini-3-pro", want: []Window{geminiUnused, geminiWeekly}},
		{name: "no matching group", report: `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[]}]}}}`, model: "gpt-6", wantErr: true},
		{name: "no groups", report: `{}`, wantErr: true},
		{name: "empty report", report: ``, model: "gemini-3-pro", wantErr: true},
		{name: "invalid JSON", report: `{`, model: "gemini-3-pro", wantErr: true},
		{name: "too large", report: strings.Repeat(" ", maxReportSize+1) + ok, model: "gemini-3-pro", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseGoogle([]byte(tc.report), tc.model, now)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ParseGoogle() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("ParseGoogle() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGoogleCommand(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	report := `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[]}]}}}`
	agy := "#!/bin/sh\n[ \"$*\" = \"usage --json\" ] || exit 2\nprintf '%s' '" + report + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "my agy"), []byte(agy), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := GoogleCommand(filepath.Join(bin, "my agy"), false, true)
	cmd[2] = strings.ReplaceAll(cmd[2], GuestDir, dir)
	if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("usage command: %v: %s", err, out)
	}
	if _, err := ReadGoogle(dir, "gemini-3-pro", time.Now()); err != nil {
		t.Fatalf("ReadGoogle() = %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("folder holds %d files, want only the report", len(entries))
	}
}

func TestGoogleCommandModels(t *testing.T) {
	for name, tc := range map[string]struct {
		agy         string
		report      bool
		wantModels  bool
		wantReport  bool
		wantFailure bool
	}{
		"models only":  {`echo "$*"`, false, true, false, false},
		"both":         {`echo "$*"`, true, true, true, false},
		"usage fails":  {`[ "$1" = models ] && echo models`, true, true, false, true},
		"models fails": {`[ "$1" = usage ] && echo usage`, true, false, true, false},
		"no models":    {`exit 0`, false, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			agy := filepath.Join(t.TempDir(), "agy")
			if err := os.WriteFile(agy, []byte("#!/bin/sh\n"+tc.agy+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := GoogleCommand(agy, true, tc.report)
			cmd[2] = strings.ReplaceAll(cmd[2], GuestDir, dir)
			if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); (err != nil) != tc.wantFailure {
				t.Errorf("command = %v: %s, want failure %v", err, out, tc.wantFailure)
			}
			models, err := ReadModels(dir)
			if tc.wantModels && (err != nil || models != "models\n") || !tc.wantModels && err == nil {
				t.Errorf("ReadModels() = %q, %v", models, err)
			}
			if _, err := os.Stat(filepath.Join(dir, reportFile)); (err == nil) != tc.wantReport {
				t.Errorf("report: %v, want one: %v", err, tc.wantReport)
			}
		})
	}
}

func TestReadGoogleWithoutReport(t *testing.T) {
	if _, err := ReadGoogle(t.TempDir(), "", time.Now()); err == nil {
		t.Fatal("ReadGoogle() without a report succeeded")
	}
}

func TestReadRefusesOversizedFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		read func(dir string) error
	}{
		{"Claude report", reportFile, func(dir string) error { _, err := Read(dir, time.Now()); return err }},
		{"Google report", reportFile, func(dir string) error { _, err := ReadGoogle(dir, "", time.Now()); return err }},
		{"model list", modelsFile, func(dir string) error { _, err := ReadModels(dir); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// Still valid when cut off, so that only the size can be refused.
			content := "{}" + strings.Repeat(" ", maxReportSize)
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := tc.read(dir); !errors.Is(err, untrusted.ErrTooLarge) {
				t.Errorf("error = %v, want %v", err, untrusted.ErrTooLarge)
			}
		})
	}
}
