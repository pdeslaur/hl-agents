// Command hl-agentctl talks to hl-agentd over its Unix socket to list agents,
// inspect runs, and dispatch microVM tasks.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pdeslaur/hl-agents/internal/dispatcher"
)

func main() {
	defaultSock := os.Getenv("HL_AGENTD_SOCK")
	if defaultSock == "" {
		defaultSock = "/var/lib/hl-agents/hl-agentd.sock"
	}

	sock := flag.String("sock", defaultSock, "path to hl-agentd Unix socket")
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}

	client := unixClient(*sock)
	var err error
	switch args[0] {
	case "agents":
		err = cmdAgents(client, os.Stdout)
	case "runs":
		err = cmdRuns(client, os.Stdout)
	case "watch":
		err = cmdWatch(context.Background(), client, os.Stdout, args[1:])
	case "run":
		err = cmdRun(client, os.Stdout, args[1:])
	case "reconcile":
		err = cmdReconcile(client, os.Stdout, args[1:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: hl-agentctl [-sock PATH] <agents|runs|watch|run|reconcile>")
	fmt.Fprintln(os.Stderr, "  agents")
	fmt.Fprintln(os.Stderr, "  runs")
	fmt.Fprintln(os.Stderr, "  watch <owner/name>")
	fmt.Fprintln(os.Stderr, "  run <agent> [-repo owner/name] [-label name] [-async] [-- command...]")
	fmt.Fprintln(os.Stderr, "  reconcile <agent> [-async]")
}

func unixClient(sock string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
	}
}

func cmdAgents(c *http.Client, out io.Writer) error {
	resp, err := c.Get("http://unix/agents")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var agents map[string]dispatcher.AgentStatus
	if err := json.NewDecoder(resp.Body).Decode(&agents); err != nil {
		return err
	}
	names := make([]string, 0, len(agents))
	for k := range agents {
		names = append(names, k)
	}
	slices.Sort(names)

	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tCLI\tMODEL\tQUOTA\tRUNNING\tPAUSED\tSCHEDULE\tREPOS")
	var paused []string
	for _, name := range names {
		a := agents[name]
		var clis, models []string
		for _, c := range a.CLIs {
			clis = append(clis, c.Name())
			models = append(models, orDash(c.Model))
		}
		var quotas []string
		for _, u := range a.RateLimitUse {
			quotas = append(quotas, fmt.Sprintf("%d/%d per %s", u.Used, u.Limit, u.Per))
		}
		pausedUntil := "-"
		if p := a.Paused; p != nil {
			pausedUntil = "until " + p.Until.UTC().Format("15:04Z")
			paused = append(paused, fmt.Sprintf("%s is paused until %s, after %d run(s) in a row failed before it started. Last: %s", name, p.Until.UTC().Format(time.RFC3339), p.Failures, p.Reason))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%s\t%s\t%s\n", name, strings.Join(clis, ","), strings.Join(models, ","), orDash(strings.Join(quotas, ", ")), a.Running, pausedUntil, orDash(a.Schedule), strings.Join(a.Repos, ","))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(paused) > 0 {
		fmt.Fprintln(out)
		for _, line := range paused {
			fmt.Fprintln(out, line)
		}
	}
	return nil
}

func cmdRuns(c *http.Client, out io.Writer) error {
	resp, err := c.Get("http://unix/runs")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var runs []dispatcher.RunRecord
	if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "LABEL\tAGENT\tCLI\tMODEL\tREPO\tSTATUS\tEXIT\tSESSION\tERROR")
	for _, r := range runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", r.Label, r.Agent, orDash(r.CLI), orDash(r.Model), orDash(r.Repo), r.Status, r.ExitCode, r.SessionID, r.Error)
	}
	return tw.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func cmdRun(c *http.Client, out io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("agent name is required")
	}
	agent := args[0]
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	repo := fs.String("repo", "", "target repository (owner/name)")
	label := fs.String("label", "", "custom Rex session label")
	async := fs.Bool("async", false, "return immediately without waiting for completion")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	reqBody := dispatcher.DispatchRequest{
		Agent:   agent,
		Repo:    *repo,
		Label:   *label,
		Async:   *async,
		Command: fs.Args(),
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	resp, err := c.Post("http://unix/runs", "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	fmt.Fprintln(out, strings.TrimSpace(string(b)))
	return nil
}

func cmdReconcile(c *http.Client, out io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("agent name is required")
	}
	agent := args[0]
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	async := fs.Bool("async", false, "return immediately without waiting for completion")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	raw, err := json.Marshal(dispatcher.ReconcileRequest{
		Agent: agent,
		Async: *async,
	})
	if err != nil {
		return err
	}
	resp, err := c.Post("http://unix/reconcile", "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		fmt.Fprintln(out, "no actionable work")
		return nil
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	fmt.Fprintln(out, strings.TrimSpace(string(b)))
	return nil
}
