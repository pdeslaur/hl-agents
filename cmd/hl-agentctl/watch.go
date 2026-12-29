package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

const (
	watchInterval = 2 * time.Second
	watchTimeout  = 10 * time.Second
	// clearScreen keeps the terminal's scrollback.
	clearScreen = "\x1b[H\x1b[2J"
	// maxTitle and maxRunError are in bytes.
	maxTitle    = 120
	maxRunError = 200
)

// cmdWatch shows a group's runs on out until ctx is done. While hl-agentd
// doesn't answer, the last list stays on screen.
func cmdWatch(ctx context.Context, c *http.Client, out io.Writer, args []string) error {
	// In a shell, an unquoted # starts a comment.
	if len(args) != 1 || !strings.Contains(args[0], " ") {
		return errors.New(`one issue is required, in quotes, such as "example/app #118"`)
	}
	key := args[0]
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	var list, shown string
	for {
		text := list
		group, err := getGroup(ctx, c, key)
		if err == nil {
			list = groupText(group, time.Now())
			text = list
		} else {
			if text != "" {
				text += "\n"
			}
			text += "Can't get the list from hl-agentd, trying again: " + untrusted.Line(err.Error(), maxRunError) + "\n"
		}
		if ctx.Err() != nil {
			return nil
		}
		if text != shown {
			if _, err := io.WriteString(out, clearScreen+text); err != nil {
				return err
			}
			shown = text
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func getGroup(ctx context.Context, c *http.Client, key string) (dispatcher.GroupRuns, error) {
	ctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	var group dispatcher.GroupRuns
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/groups/"+url.PathEscape(key), nil)
	if err != nil {
		return group, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return group, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return group, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return group, json.NewDecoder(resp.Body).Decode(&group)
}

// groupText is what watch shows for group at now, in now's time zone.
func groupText(group dispatcher.GroupRuns, now time.Time) string {
	var b strings.Builder
	b.WriteString(untrusted.Line(group.Key, maxTitle))
	if title := untrusted.Line(group.Title, maxTitle); title != "" {
		b.WriteString("  " + title)
	}
	b.WriteString("\n")
	if link := untrusted.URL(group.URL); link != "" {
		b.WriteString(link + "\n")
	}
	if group.PullRequest > 0 {
		fmt.Fprintf(&b, "Pull request  #%d\n", group.PullRequest)
	}
	b.WriteString("\n")
	if len(group.Runs) == 0 {
		b.WriteString("No runs yet. Waiting for the first one.\n")
		return b.String()
	}
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tWORK\tSTARTED\tTOOK\tRESULT")
	for _, r := range group.Runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Agent, orDash(untrusted.Line(r.Work, maxTitle)), startedText(r.StartedAt, now), tookText(r, now), resultText(r))
	}
	_ = tw.Flush()
	return b.String()
}

// startedText leaves out the date of a run that started today.
func startedText(started, now time.Time) string {
	started = started.In(now.Location())
	if started.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return started.Format("15:04")
	}
	return started.Format("2006-01-02 15:04")
}

func tookText(r dispatcher.RunRecord, now time.Time) string {
	end := now
	if r.FinishedAt != nil {
		end = *r.FinishedAt
	} else if r.Status != "running" {
		return "-"
	}
	took := int(max(end.Sub(r.StartedAt), 0).Seconds())
	if took >= 3600 {
		return fmt.Sprintf("%dh%02dm%02ds", took/3600, took/60%60, took%60)
	}
	return fmt.Sprintf("%dm%02ds", took/60, took%60)
}

func resultText(r dispatcher.RunRecord) string {
	if r.Status != "failed" {
		return r.Status
	}
	if reason := untrusted.Line(r.Error, maxRunError); reason != "" {
		return "failed: " + reason
	}
	return fmt.Sprintf("failed: exit code %d", r.ExitCode)
}
