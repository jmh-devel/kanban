package agent

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/jmh-devel/kanban/internal/state"
)

// RunnerInfo describes a configured agent runner plus its live local availability.
type RunnerInfo struct {
	ID                string                   `json:"id"`
	DisplayName       string                   `json:"display_name"`
	Kind              string                   `json:"kind"`
	Binary            string                   `json:"binary,omitempty"`
	AvailableLocal    bool                     `json:"available_local"`
	TsctlRunner       string                   `json:"tsctl_runner,omitempty"`
	Capabilities      state.RunnerCapabilities `json:"capabilities"`
	UnavailableReason string                   `json:"unavailable_reason,omitempty"`
}

// TsctlRunnerName maps a kanban runner ID to its canonical tsctl runner identifier.
// Specifically maps agy -> antigravity (never legacy gemini).
func TsctlRunnerName(config state.Config, runnerName string) string {
	name := strings.TrimSpace(runnerName)
	if name == "" {
		return "antigravity"
	}
	rc := config.Runner(name)
	if strings.TrimSpace(rc.TsctlRunner) != "" {
		return strings.TrimSpace(rc.TsctlRunner)
	}
	switch strings.ToLower(name) {
	case "agy", "antigravity":
		return "antigravity"
	default:
		return name
	}
}

// ProbeRunners returns structured metadata and local PATH availability for all configured runners.
func ProbeRunners(config state.Config) []RunnerInfo {
	return probeRunnersWithLookPath(config, exec.LookPath)
}

func probeRunnersWithLookPath(config state.Config, lookPath func(string) (string, error)) []RunnerInfo {
	names := config.RunnerNames()
	out := make([]RunnerInfo, 0, len(names))
	for _, name := range names {
		rc := config.Runner(name)
		kind := rc.Kind
		if kind == "" {
			kind = "local_cli"
		}
		display := rc.DisplayName
		if display == "" {
			display = name
		}
		info := RunnerInfo{
			ID:           name,
			DisplayName:  display,
			Kind:         kind,
			TsctlRunner:  TsctlRunnerName(config, name),
			Capabilities: rc.Capabilities,
		}
		switch kind {
		case state.ManualRunner:
			info.AvailableLocal = true
		case "tsctl_dispatch":
			info.Binary = "tsctl"
			if _, err := lookPath("tsctl"); err == nil {
				info.AvailableLocal = true
			} else {
				info.UnavailableReason = "tsctl binary not found in PATH on this host (use Enqueue to tsctl Queue)"
			}
		default:
			bin := resolveRunnerBinary(name, rc, lookPath)
			info.Binary = bin
			if bin != "" {
				if _, err := lookPath(bin); err == nil {
					info.AvailableLocal = true
				} else {
					info.UnavailableReason = fmt.Sprintf("%s not found in PATH on this host (preview & tsctl enqueue remain available)", bin)
				}
			}
		}
		out = append(out, info)
	}
	return out
}

func resolveRunnerBinary(name string, rc state.RunnerConfig, lookPath func(string) (string, error)) string {
	cmd := strings.TrimSpace(rc.Command)
	if cmd == "" {
		cmd = name
	}
	if strings.EqualFold(name, "agy") || strings.EqualFold(rc.Adapter, "agy") {
		if _, err := lookPath(cmd); err == nil {
			return cmd
		}
		if cmd == "agy" {
			if _, err := lookPath("antigravity"); err == nil {
				return "antigravity"
			}
		}
	}
	return cmd
}

func issueDirectivePrompt(repo string, issue int, mode string) string {
	return fmt.Sprintf(
		"Work on %s#%d in %s mode. Read the issue context and repository guidelines, then execute the %s workflow.",
		repo, issue, mode, mode,
	)
}

// BuildArgv constructs the exact argument vector for executing a runner without shell interpolation.
func BuildArgv(config state.Config, repo string, issue int, runnerName string, mode string) ([]string, error) {
	runner := config.Runner(runnerName)
	if runnerName != state.ManualRunner && runner.Kind == "" {
		return nil, fmt.Errorf("runner %q is not configured", runnerName)
	}
	repoConfig := config.Repos[repo]
	reposFile := ResolveReposFile(repoConfig.ReposFile)
	tsctlRunner := TsctlRunnerName(config, runnerName)

	switch runner.Kind {
	case state.ManualRunner:
		target := repoConfig.RepoKey
		if target == "" {
			target = repo
		}
		args := []string{"tsctl", "agent", "dispatch", target, "--runner", tsctlRunner, "--issue", strconv.Itoa(issue), "--mode", mode}
		if reposFile != "" {
			args = append(args, "--repos-file", reposFile)
		}
		return args, nil
	case "tsctl_dispatch":
		if repoConfig.RepoKey == "" {
			return nil, fmt.Errorf("repo %s has no repo_key; run: kanban config set-repo-key --repo-key NAME", repo)
		}
		args := []string{"tsctl", "agent", "dispatch", repoConfig.RepoKey, "--runner", tsctlRunner, "--issue", strconv.Itoa(issue), "--mode", mode}
		if reposFile != "" {
			args = append(args, "--repos-file", reposFile)
		}
		return args, nil
	case "local_cli":
		return buildLocalCLIArgv(runnerName, runner, repo, issue, mode), nil
	default:
		return nil, fmt.Errorf("runner %q has unsupported kind %q", runnerName, runner.Kind)
	}
}

func buildLocalCLIArgv(runnerName string, runner state.RunnerConfig, repo string, issue int, mode string) []string {
	bin := strings.TrimSpace(runner.Command)
	if bin == "" {
		bin = runnerName
	}
	prompt := issueDirectivePrompt(repo, issue, mode)

	if len(runner.ArgsTemplate) > 0 {
		argv := make([]string, 0, len(runner.ArgsTemplate)+1+len(runner.ExtraArgs))
		argv = append(argv, bin)
		replacer := strings.NewReplacer(
			"{repo}", repo,
			"{issue}", strconv.Itoa(issue),
			"{mode}", mode,
			"{prompt}", prompt,
		)
		for _, tok := range runner.ArgsTemplate {
			argv = append(argv, replacer.Replace(tok))
		}
		argv = append(argv, runner.ExtraArgs...)
		return argv
	}

	adapter := strings.ToLower(strings.TrimSpace(runner.Adapter))
	if adapter == "" {
		adapter = strings.ToLower(strings.TrimSpace(runnerName))
	}
	isImplement := strings.EqualFold(mode, "implement")

	var argv []string
	switch adapter {
	case "codex":
		if isImplement {
			argv = []string{bin, "exec", "--full-auto", prompt}
		} else {
			argv = []string{bin, "exec", "--sandbox", "read-only", prompt}
		}
	case "claude":
		permMode := "plan"
		if isImplement {
			permMode = "acceptEdits"
		}
		argv = []string{bin, "-p", prompt, "--permission-mode", permMode}
	case "copilot":
		argv = []string{bin, "--no-color", "-p", prompt}
		if isImplement {
			argv = append(argv, "--allow-all")
		}
	case "agy", "antigravity":
		agyMode := "plan"
		if isImplement {
			agyMode = "accept-edits"
		}
		argv = []string{bin, "--no-server", "--prompt", prompt, "--output-format", "stream-json", "--mode", agyMode}
	case "grok":
		argv = []string{bin, "-p", prompt}
	default:
		argv = []string{bin, "-p", prompt}
	}

	if len(runner.ExtraArgs) > 0 {
		argv = append(argv, runner.ExtraArgs...)
	}
	return argv
}
