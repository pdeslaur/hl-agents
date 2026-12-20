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
	"syscall"
	"time"
)

// PlanClaude is a Claude subscription, reported by Claude Code's status line.
const PlanClaude = "claude"

// GuestDir is where a plan's usage directory is mounted in the microVM.
const GuestDir = "/run/hl-agents/usage"

const (
	reportFile    = "usage.json"
	maxReportSize = 1 << 20
	// maxWindow is longer than any rate limit window, to discard reset times
	// that can't be right.
	maxWindow = 8 * 24 * time.Hour
)

// statusLineCommand saves the status line's input. The input has no
// rate_limits before a session's first response, so it's skipped until then.
const statusLineCommand = `i=$(cat); case "$i" in *'"rate_limits"'*) ` +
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

// Args returns the arguments that make plan's CLI report its usage to GuestDir.
func Args(plan string) ([]string, error) {
	if plan != PlanClaude {
		return nil, fmt.Errorf("unknown usage plan %q", plan)
	}
	settings, err := json.Marshal(map[string]any{
		"statusLine": map[string]string{"type": "command", "command": statusLineCommand},
	})
	if err != nil {
		return nil, err
	}
	return []string{"--settings", string(settings)}, nil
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
