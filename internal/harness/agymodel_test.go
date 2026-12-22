package harness

import (
	"strings"
	"testing"
)

func TestResolveAgyModel(t *testing.T) {
	const list = `claude-opus-5-5-medium   Claude Opus 5.5 (Medium)
claude-opus-5-5-high     Claude Opus 5.5 (High)
gemini-4-neon-medium     Gemini 4 Neon (Medium)
gemini-helium-medium     Gemini Helium (Medium)
gemini-pro-orchestrator  Orchestrator (Neon)
gemini-solo-3            Solo
`
	for name, tc := range map[string]struct {
		model, list, want string
	}{
		"effort":                 {"claude-opus-high", list, "claude-opus-5-5-high"},
		"no effort":              {"claude-opus", list, "claude-opus-5-5-medium"},
		"version in the middle":  {"gemini-neon-medium", list, "gemini-4-neon-medium"},
		"full name":              {"claude-opus-5-5-high", list, "claude-opus-5-5-high"},
		"ID without a version":   {"gemini-helium-medium", list, "gemini-helium-medium"},
		"no version, no effort":  {"gemini-helium", list, "gemini-helium-medium"},
		"ID without an effort":   {"gemini-pro-orchestrator", list, "gemini-pro-orchestrator"},
		"family has no medium":   {"gemini-solo", list, "gemini-solo-3"},
		"display name":           {"Orchestrator (Neon)", list, "Orchestrator (Neon)"},
		"one-word display name":  {"Solo", list, "Solo"},
		"newer, listed last":     {"claude-opus", list + "claude-opus-6-medium Claude Opus 6 (Medium)\n", "claude-opus-6-medium"},
		"newer, listed first":    {"claude-opus", "claude-opus-6-medium Claude Opus 6 (Medium)\n" + list, "claude-opus-6-medium"},
		"numbers, not text":      {"claude-opus", "claude-opus-5-9-medium\nclaude-opus-5-10-medium\n", "claude-opus-5-10-medium"},
		"versions with dots":     {"gemini-pro", "gemini-3.10-pro-medium\ngemini-3.9-pro-medium\n", "gemini-3.10-pro-medium"},
		"newer in other effort":  {"claude-opus-high", list + "claude-opus-6-medium\n", "claude-opus-5-5-high"},
		"no such family":         {"claude-nosuch", list, ""},
		"no such effort":         {"claude-opus-max", list, ""},
		"only part of a family":  {"claude", list, ""},
		"exact ID wins":          {"claude-opus", list + "claude-opus Claude Opus\n", "claude-opus"},
		"lines that aren't IDs":  {"claude-opus", "Models:\n\n--claude-opus-9-medium x\n" + list, "claude-opus-5-5-medium"},
		"case doesn't matter":    {"Claude-Opus", list, "claude-opus-5-5-medium"},
		"nothing listed at all":  {"claude-opus", "", ""},
		"carriage return ending": {"claude-opus", "claude-opus-5-medium\r\n", "claude-opus-5-medium"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ResolveAgyModel(tc.model, tc.list)
			if got != tc.want {
				t.Errorf("ResolveAgyModel() = %q, want %q", got, tc.want)
			}
			if tc.want == "" && (err == nil || !strings.Contains(err.Error(), tc.model)) || tc.want != "" && err != nil {
				t.Errorf("ResolveAgyModel() error = %v", err)
			}
		})
	}
}

func TestIsShortAgyModel(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-opus":             true,
		"claude-opus-high":        true,
		"gemini-pro-orchestrator": true,
		"claude-opus-5-5-high":    false,
		"Orchestrator (Neon)":     false,
		"":                        false,
	} {
		if got := IsShortAgyModel(model); got != want {
			t.Errorf("IsShortAgyModel(%q) = %v, want %v", model, got, want)
		}
	}
}
