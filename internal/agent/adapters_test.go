package agent

import (
	"errors"
	"strings"
	"testing"

	"github.com/jmh-devel/kanban/internal/state"
)

func TestFullSpectrumRunnerAdapters(t *testing.T) {
	cfg := state.DefaultConfig()
	for _, want := range []string{"codex", "claude", "copilot", "agy", "grok", "manual"} {
		found := false
		for _, r := range cfg.RunnerNames() {
			if r == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("DefaultConfig().RunnerNames() = %v, missing %q", cfg.RunnerNames(), want)
		}
	}

	// Ensure retired gemini CLI is never registered as a default runner.
	for _, r := range cfg.RunnerNames() {
		if strings.EqualFold(r, "gemini") {
			t.Fatalf("retired gemini runner must not be registered; got %v", cfg.RunnerNames())
		}
	}

	cases := []struct {
		runner    string
		mode      string
		wantBin   string
		wantFlags []string
	}{
		{"codex", "implement", "codex", []string{"exec", "--full-auto"}},
		{"codex", "plan", "codex", []string{"exec", "--sandbox", "read-only"}},
		{"claude", "implement", "claude", []string{"-p", "--permission-mode", "acceptEdits"}},
		{"claude", "plan", "claude", []string{"-p", "--permission-mode", "plan"}},
		{"copilot", "implement", "copilot", []string{"--no-color", "-p", "--allow-all"}},
		{"copilot", "plan", "copilot", []string{"--no-color", "-p"}},
		{"agy", "implement", "agy", []string{"--no-server", "--prompt", "--output-format", "stream-json", "--mode", "accept-edits"}},
		{"agy", "plan", "agy", []string{"--no-server", "--prompt", "--output-format", "stream-json", "--mode", "plan"}},
		{"grok", "implement", "grok", []string{"-p"}},
	}

	for _, tc := range cases {
		argv, err := BuildArgv(cfg, "jmh-devel/kanban", 44, tc.runner, tc.mode)
		if err != nil {
			t.Fatalf("BuildArgv(%s, %s) error: %v", tc.runner, tc.mode, err)
		}
		if len(argv) < 2 || argv[0] != tc.wantBin {
			t.Fatalf("BuildArgv(%s, %s) = %v, want bin %q", tc.runner, tc.mode, argv, tc.wantBin)
		}
		joined := strings.Join(argv, " ")
		for _, flag := range tc.wantFlags {
			if !strings.Contains(joined, flag) {
				t.Fatalf("BuildArgv(%s, %s) = %q, missing flag %q", tc.runner, tc.mode, joined, flag)
			}
		}
		if !strings.Contains(joined, "jmh-devel/kanban#44") {
			t.Fatalf("BuildArgv(%s, %s) = %q, missing issue context", tc.runner, tc.mode, joined)
		}
	}

	if got := TsctlRunnerName(cfg, "agy"); got != "antigravity" {
		t.Fatalf("TsctlRunnerName(agy) = %q, want antigravity", got)
	}
}

func TestProbeRunnersReportsLocalAndMissingBinaries(t *testing.T) {
	cfg := state.DefaultConfig()
	fakeLookPath := func(name string) (string, error) {
		switch name {
		case "codex", "claude", "copilot", "agy":
			return "/usr/local/bin/" + name, nil
		default:
			return "", errors.New("not found")
		}
	}
	infos := probeRunnersWithLookPath(cfg, fakeLookPath)
	byID := map[string]RunnerInfo{}
	for _, inf := range infos {
		byID[inf.ID] = inf
	}
	for _, present := range []string{"codex", "claude", "copilot", "agy", "manual"} {
		if !byID[present].AvailableLocal {
			t.Fatalf("expected %q to be AvailableLocal=true, got %+v", present, byID[present])
		}
	}
	if byID["grok"].AvailableLocal {
		t.Fatalf("expected grok to be AvailableLocal=false when absent from PATH")
	}
	if byID["grok"].UnavailableReason == "" {
		t.Fatalf("expected helpful UnavailableReason for missing grok binary")
	}
	if byID["agy"].TsctlRunner != "antigravity" {
		t.Fatalf("agy TsctlRunner = %q, want antigravity", byID["agy"].TsctlRunner)
	}
}
