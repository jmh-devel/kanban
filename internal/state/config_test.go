package state

import (
	"reflect"
	"testing"
)

func TestDefaultRunnerIsCodex(t *testing.T) {
	if DefaultRunner != "codex" {
		t.Fatalf("DefaultRunner = %q, want codex", DefaultRunner)
	}
}

func TestRunnerNamesIncludeDefaultAndManual(t *testing.T) {
	config := Config{
		Runners: map[string]RunnerConfig{
			"claude": {Kind: "local_cli", Command: "claude"},
		},
	}

	got := config.RunnerNames()
	want := []string{"claude", DefaultRunner, ManualRunner}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RunnerNames() = %v, want %v", got, want)
	}
}

func TestRunnerNamesExcludesTsctlName(t *testing.T) {
	config := Config{
		Runners: map[string]RunnerConfig{
			"claude": {Kind: "tsctl_dispatch"},
			"codex":  {Kind: "tsctl_dispatch"},
			"tsctl":  {Kind: "tsctl_dispatch"},
		},
	}

	got := config.RunnerNames()
	for _, name := range got {
		if name == "tsctl" {
			t.Fatalf("RunnerNames() includes %q; should be filtered out", name)
		}
	}
	// claude and codex must remain even though they are tsctl_dispatch kind
	found := map[string]bool{}
	for _, n := range got {
		found[n] = true
	}
	if !found["claude"] || !found["codex"] {
		t.Fatalf("RunnerNames() missing expected runners; got %v", got)
	}
}

func TestRunnerUsesBuiltInDefaultWhenMissing(t *testing.T) {
	config := Config{Runners: map[string]RunnerConfig{}}

	runner := config.Runner(DefaultRunner)
	if runner.Kind != "local_cli" || runner.Command != DefaultRunner {
		t.Fatalf("Runner(DefaultRunner) = %+v", runner)
	}

	manual := config.Runner(ManualRunner)
	if manual.Kind != ManualRunner {
		t.Fatalf("Runner(ManualRunner) = %+v", manual)
	}
}

func TestReviewAgentDefaults(t *testing.T) {
	config := Config{}
	applyDefaults(&config)

	if config.ReviewRunner() != DefaultRunner {
		t.Fatalf("ReviewRunner() = %q", config.ReviewRunner())
	}
	if config.ReviewMode() != "auto" {
		t.Fatalf("ReviewMode() = %q", config.ReviewMode())
	}
	if !config.ReviewAutoMerge() || !config.ReviewDeleteBranch() {
		t.Fatalf("review merge defaults = auto_merge:%v delete_branch:%v", config.ReviewAutoMerge(), config.ReviewDeleteBranch())
	}
}

func TestReviewAgentModeValidation(t *testing.T) {
	t.Setenv("KANBAN_CONFIG_DIR", t.TempDir())
	config := DefaultConfig()
	config.ReviewAgent.Mode = "sometimes"

	if err := SaveConfig(config); err == nil {
		t.Fatal("expected invalid review mode error")
	}
}
