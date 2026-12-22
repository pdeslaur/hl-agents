// Package usage reads how much of a model subscription's rate limits is used,
// as reported by the agents running on it.
package usage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// PlanClaude is a Claude subscription, reported by Claude Code's status line.
const PlanClaude = "claude"

// PlanGoogle is a Google AI subscription, reported by agy usage --json in a
// microVM that hl-agentd starts for it before each run.
const PlanGoogle = "google"

// GuestDir is where a plan's usage directory is mounted in the microVM.
const GuestDir = "/run/hl-agents/usage"

const (
	reportFile    = "usage.json"
	modelsFile    = "models.txt"
	maxReportSize = 1 << 20
	// maxWindow is longer than any rate limit window, to discard reset times
	// that can't be right.
	maxWindow = 8 * 24 * time.Hour
)

// StatusLineCommand is a Claude Code status line that saves its input as the
// plan's report. The input has no rate_limits before a session's first
// response, so it's skipped until then.
const StatusLineCommand = `i=$(cat); case "$i" in *'"rate_limits"'*) ` +
	`t=` + GuestDir + `/.$$; printf %s "$i" > "$t" && mv "$t" ` + GuestDir + `/` + reportFile + `;; esac`

// ceilingPercent is the most of a window that agents may use, however close
// its reset is, so you're never locked out right before one. A maxPercent
// above it raises it.
const ceilingPercent = 95

// Window is one rate limit window of a plan.
type Window struct {
	Name        string
	Length      time.Duration
	UsedPercent float64
	ResetsAt    time.Time
}

// Allowed returns the percentage of w that agents may use at now. The share
// kept back for you, 100 - maxPercent, shrinks as the reset gets closer,
// because whatever is left of it at the reset is lost: it's all of it right
// after a reset and none of it just before the next, capped at ceilingPercent.
func (w Window) Allowed(maxPercent int, now time.Time) float64 {
	left := min(max(w.ResetsAt.Sub(now), 0), w.Length)
	reserve := float64(100-maxPercent) * float64(left) / float64(w.Length)
	return min(100-reserve, float64(max(maxPercent, ceilingPercent)))
}

// Dir returns the host directory holding plan's latest report.
func Dir(stateDir, plan string) string {
	return filepath.Join(stateDir, "usage", plan)
}

// Read returns the windows in dir's latest report that haven't reset since.
// It returns none when there's no report yet.
func Read(dir string, now time.Time) ([]Window, error) {
	raw, err := readReport(filepath.Join(dir, reportFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read usage report: %w", err)
	}

	type limit struct {
		UsedPercentage float64 `json:"used_percentage"`
		ResetsAt       int64   `json:"resets_at"`
	}
	var report struct {
		RateLimits struct {
			FiveHour *limit `json:"five_hour"`
			SevenDay *limit `json:"seven_day"`
		} `json:"rate_limits"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return nil, fmt.Errorf("parse usage report: %w", err)
	}

	var windows []Window
	add := func(name string, length time.Duration, l *limit) {
		if l == nil {
			return
		}
		resetsAt := time.Unix(l.ResetsAt, 0).UTC()
		if !resetsAt.After(now) || resetsAt.After(now.Add(maxWindow)) {
			return
		}
		windows = append(windows, Window{Name: name, Length: length, UsedPercent: l.UsedPercentage, ResetsAt: resetsAt})
	}
	add("5-hour", 5*time.Hour, report.RateLimits.FiveHour)
	add("7-day", 7*24*time.Hour, report.RateLimits.SevenDay)
	return windows, nil
}

// ParseGoogle returns the windows in raw, an agy usage --json report, that
// apply to model and haven't reset at now. When a group's description lists
// model, that group applies; otherwise Gemini models use the group named for
// Gemini, and other models the rest. With no model, every group applies, so
// the fullest one decides. A bucket with no reset time is unused, so it gives
// no window.
func ParseGoogle(raw []byte, model string, now time.Time) ([]Window, error) {
	if len(raw) > maxReportSize {
		return nil, fmt.Errorf("usage report is larger than %d bytes", maxReportSize)
	}
	var report struct {
		Command struct {
			Data struct {
				Groups []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Buckets     []struct {
						Window            string   `json:"window"`
						RemainingFraction *float64 `json:"remaining_fraction"`
						ResetTime         string   `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return nil, fmt.Errorf("parse usage report: %w", err)
	}

	groups := report.Command.Data.Groups
	byDescription := false
	if model != "" {
		for _, g := range groups {
			if groupListsModel(g.Description, model) {
				byDescription = true
				break
			}
		}
	}
	gemini := isGeminiModel(model)
	var windows []Window
	matched := false
	for _, g := range groups {
		if model != "" {
			if byDescription {
				if !groupListsModel(g.Description, model) {
					continue
				}
			} else if strings.Contains(strings.ToLower(g.Name), "gemini") != gemini {
				continue
			}
		}
		matched = true
		for _, b := range g.Buckets {
			var name string
			var length time.Duration
			switch b.Window {
			case "5h":
				name, length = "5-hour", 5*time.Hour
			case "weekly":
				name, length = "weekly", 7*24*time.Hour
			default:
				continue
			}
			if b.RemainingFraction == nil || b.ResetTime == "" {
				continue
			}
			resetsAt, err := time.Parse(time.RFC3339, b.ResetTime)
			if err != nil || !resetsAt.After(now) || resetsAt.After(now.Add(maxWindow)) {
				continue
			}
			used := min(max(100-100**b.RemainingFraction, 0), 100)
			windows = append(windows, Window{Name: g.Name + " " + name, Length: length, UsedPercent: used, ResetsAt: resetsAt.UTC()})
		}
	}
	if !matched {
		if model == "" {
			return nil, errors.New("usage report has no quota groups")
		}
		return nil, fmt.Errorf("usage report has no quota group for model %q", model)
	}
	return windows, nil
}

// groupListsModel reports whether a group's description (such as
// "Models within this group: Gemini Neon, Orchestrator (Neon)") names model.
func groupListsModel(description, model string) bool {
	if description == "" || model == "" {
		return false
	}
	list := description
	if _, after, ok := strings.Cut(list, ":"); ok {
		list = after
	}
	want := strings.TrimSpace(model)
	for item := range strings.SplitSeq(list, ",") {
		if strings.EqualFold(strings.TrimSpace(item), want) {
			return true
		}
	}
	return false
}

// isGeminiModel reports whether model belongs to the Gemini quota group.
// Unknown names return false so they keep the non-Gemini group fallback.
func isGeminiModel(model string) bool {
	m := strings.ToLower(model)
	if strings.Contains(m, "claude") || strings.Contains(m, "gpt") {
		return false
	}
	for _, kw := range []string{"gemini", "orchestrator", "neon", "carbon", "helium", "hydrogen"} {
		if strings.Contains(m, kw) {
			return true
		}
	}
	return false
}

// GoogleCommand returns the command line of a microVM that saves to GuestDir
// what agy, run as program, prints: the output of agy models when models is
// set, and the report of agy usage --json when report is. Models come first, so
// they're saved even if the report fails, which decides the exit code when both
// are set. Each file is written next to its final name first, so it's never
// read half-written.
func GoogleCommand(program string, models, report bool) []string {
	var steps []string
	save := func(args, file string) {
		steps = append(steps, `"$0" `+args+` > "$t" && mv "$t" `+GuestDir+`/`+file)
	}
	if models {
		save("models", modelsFile)
	}
	if report {
		save("usage --json", reportFile)
	}
	return []string{"sh", "-c", `t=` + GuestDir + `/.$$; ` + strings.Join(steps, "; "), program}
}

// ReadModels returns the output of agy models in dir, saved by GoogleCommand.
// Missing or empty output is an error: agy couldn't list its models.
func ReadModels(dir string) (string, error) {
	raw, err := readReport(filepath.Join(dir, modelsFile))
	if err != nil {
		return "", fmt.Errorf("read model list: %w", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", errors.New("agy listed no models")
	}
	return string(raw), nil
}

// ReadGoogle returns the windows in dir's report, saved by GoogleCommand, that
// apply to model and haven't reset at now. A missing report is an error: the
// check that should have written it failed.
func ReadGoogle(dir, model string, now time.Time) ([]Window, error) {
	raw, err := readReport(filepath.Join(dir, reportFile))
	if err != nil {
		return nil, fmt.Errorf("read usage report: %w", err)
	}
	return ParseGoogle(raw, model, now)
}

// readReport reads a file that microVMs can replace, so it refuses symlinks
// and anything else that isn't a regular file.
func readReport(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return io.ReadAll(io.LimitReader(f, maxReportSize))
}
