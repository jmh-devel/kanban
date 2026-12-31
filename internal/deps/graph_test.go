package deps

import (
	"strings"
	"testing"

	"github.com/jmh-devel/kanban/internal/github"
	"github.com/jmh-devel/kanban/internal/repo"
)

func TestParseBodySupportsKeywordsMultiRefsCrossRepoAndIgnoresCodeBlocks(t *testing.T) {
	body := strings.Join([]string{
		"## Dependencies",
		"- Blocked by #12, #14 and tacitness/tsctl#1204",
		"- Depends on: #15",
		"- Blocks #20, #21",
		"```markdown",
		"Blocked by #999",
		"Blocks #888",
		"```",
		"Inline example `Blocked by #777` should be ignored.",
	}, "\n")

	blockedBy, blocks := ParseBody("jmh-devel/kanban", body)

	gotIn := make([]string, 0, len(blockedBy))
	for _, r := range blockedBy {
		gotIn = append(gotIn, r.Key("jmh-devel/kanban"))
	}
	wantIn := []string{"#12", "#14", "tacitness/tsctl#1204", "#15"}
	if strings.Join(gotIn, ",") != strings.Join(wantIn, ",") {
		t.Fatalf("blockedBy = %v, want %v", gotIn, wantIn)
	}

	gotOut := make([]string, 0, len(blocks))
	for _, r := range blocks {
		gotOut = append(gotOut, r.Key("jmh-devel/kanban"))
	}
	wantOut := []string{"#20", "#21"}
	if strings.Join(gotOut, ",") != strings.Join(wantOut, ",") {
		t.Fatalf("blocks = %v, want %v", gotOut, wantOut)
	}
}

func TestBuildComputesBlockersCriticalPathLayersAndClosedResolution(t *testing.T) {
	board := github.Board{
		Repo: repo.Details{Slug: "jmh-devel/kanban"},
		Sections: []github.Section{
			{
				Title: "Backlog",
				Issues: []github.Issue{
					{Number: 1, Title: "Foundation schema", State: "open"},
					{Number: 2, Title: "API graph endpoint", Body: "Blocked by #1", State: "open"},
					{Number: 3, Title: "Interactive SVG DAG", Body: "Depends on #2\nBlocked by #9", State: "open"},
					{Number: 4, Title: "Standalone docs", State: "open"},
				},
			},
		},
		ClosedIssues: []github.Issue{
			{Number: 9, Title: "Already shipped auth", State: "closed"},
		},
	}

	g := Build(board)

	if g.Stats.OpenIssues != 4 {
		t.Fatalf("OpenIssues = %d, want 4", g.Stats.OpenIssues)
	}
	if g.Stats.BlockedIssues != 2 {
		t.Fatalf("BlockedIssues = %d, want 2 (#2 and #3)", g.Stats.BlockedIssues)
	}
	if g.Stats.ReadyIssues != 2 {
		t.Fatalf("ReadyIssues = %d, want 2 (#1 and #4)", g.Stats.ReadyIssues)
	}
	if strings.Join(g.CriticalPath, "->") != "#1->#2->#3" {
		t.Fatalf("CriticalPath = %v, want [#1 #2 #3]", g.CriticalPath)
	}

	n3, ok := g.NodeByNumber(3)
	if !ok {
		t.Fatalf("expected node #3")
	}
	if !n3.IsBlocked {
		t.Fatalf("expected #3 to be blocked by open #2")
	}
	if strings.Join(n3.OpenBlockers, ",") != "#2" {
		t.Fatalf("#3 OpenBlockers = %v, want [#2] (closed #9 must not count as open blocker)", n3.OpenBlockers)
	}
	if !n3.OnCriticalPath {
		t.Fatalf("expected #3 on critical path")
	}
	if n3.Layer != 2 {
		t.Fatalf("#3 layer = %d, want 2", n3.Layer)
	}

	n1, _ := g.NodeByNumber(1)
	if n1.IsBlocked {
		t.Fatalf("expected #1 to be ready/unblocked")
	}
	if strings.Join(n1.Blocks, ",") != "#2" {
		t.Fatalf("#1 Blocks = %v, want [#2]", n1.Blocks)
	}
}

func TestBuildDetectsCyclesSafelyAndRendersCLI(t *testing.T) {
	board := github.Board{
		Repo: repo.Details{Slug: "jmh-devel/kanban"},
		Sections: []github.Section{
			{
				Title: "Backlog",
				Issues: []github.Issue{
					{Number: 10, Title: "Cycle A", Body: "Blocked by #11", State: "open"},
					{Number: 11, Title: "Cycle B", Body: "Blocked by #10", State: "open"},
				},
			},
		},
	}

	g := Build(board)
	if g.Stats.CycleCount != 1 {
		t.Fatalf("CycleCount = %d, want 1", g.Stats.CycleCount)
	}
	n10, _ := g.NodeByNumber(10)
	if !n10.InCycle {
		t.Fatalf("expected #10 marked InCycle")
	}

	uni := RenderCLI(g, RenderOptions{})
	if !strings.Contains(uni, "Cycle Warnings") || !strings.Contains(uni, "#10") || !strings.Contains(uni, "[BLOCKED]") {
		t.Fatalf("unexpected Unicode CLI render:\n%s", uni)
	}

	ascii := RenderCLI(g, RenderOptions{ASCII: true})
	if !strings.Contains(ascii, "-->") || !strings.Contains(ascii, "[CYCLE]") {
		t.Fatalf("unexpected ASCII CLI render:\n%s", ascii)
	}
}
