package deps

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jmh-devel/kanban/internal/github"
)

// Ref identifies an issue within the current repository or a cross-repo reference.
type Ref struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
}

// Key returns the canonical graph key for a reference ("#42" for local, "org/repo#42" for cross-repo).
func (r Ref) Key(currentRepo string) string {
	if r.Repo != "" && !strings.EqualFold(r.Repo, currentRepo) {
		return fmt.Sprintf("%s#%d", r.Repo, r.Number)
	}
	return fmt.Sprintf("#%d", r.Number)
}

// Node represents an issue vertex in the GitJeera dependency graph.
type Node struct {
	Key            string   `json:"key"`
	Repo           string   `json:"repo,omitempty"`
	Number         int      `json:"number"`
	Title          string   `json:"title"`
	State          string   `json:"state"` // "open", "closed", "external"
	Lane           string   `json:"lane"`  // "backlog", "in-progress", "review", "done", "external"
	URL            string   `json:"url,omitempty"`
	Milestone      string   `json:"milestone,omitempty"`
	Labels         []string `json:"labels,omitempty"`
	BlockedBy      []string `json:"blocked_by,omitempty"`
	Blocks         []string `json:"blocks,omitempty"`
	OpenBlockers   []string `json:"open_blockers,omitempty"`
	IsBlocked      bool     `json:"is_blocked"`
	InCycle        bool     `json:"in_cycle"`
	OnCriticalPath bool     `json:"on_critical_path"`
	Layer          int      `json:"layer"`
}

// Edge represents a directed dependency (From blocks To / To depends on From).
type Edge struct {
	From           string `json:"from"`
	To             string `json:"to"`
	Resolved       bool   `json:"resolved"`
	InCycle        bool   `json:"in_cycle"`
	OnCriticalPath bool   `json:"on_critical_path"`
}

// Stats summarizes graph health and readiness metrics.
type Stats struct {
	TotalIssues     int `json:"total_issues"`
	OpenIssues      int `json:"open_issues"`
	ConnectedIssues int `json:"connected_issues"`
	BlockedIssues   int `json:"blocked_issues"`
	ReadyIssues     int `json:"ready_issues"`
	EdgeCount       int `json:"edge_count"`
	CycleCount      int `json:"cycle_count"`
	CriticalPathLen int `json:"critical_path_len"`
}

// IssueSummary is the compact per-issue dependency payload embedded in board responses.
type IssueSummary struct {
	BlockedBy      []string `json:"blocked_by,omitempty"`
	Blocks         []string `json:"blocks,omitempty"`
	OpenBlockers   []string `json:"open_blockers,omitempty"`
	IsBlocked      bool     `json:"is_blocked"`
	InCycle        bool     `json:"in_cycle,omitempty"`
	OnCriticalPath bool     `json:"on_critical_path,omitempty"`
}

// Graph is the complete dependency DAG and analytics snapshot for a repository board.
type Graph struct {
	Repo         string     `json:"repo"`
	Nodes        []Node     `json:"nodes"`
	Edges        []Edge     `json:"edges"`
	CriticalPath []string   `json:"critical_path,omitempty"`
	Cycles       [][]string `json:"cycles,omitempty"`
	Stats        Stats      `json:"stats"`
	byKey        map[string]*Node
	byNumber     map[int]*Node
}

// NodeByNumber returns the graph node for a local issue number, if present.
func (g *Graph) NodeByNumber(number int) (*Node, bool) {
	if g == nil || g.byNumber == nil {
		return nil, false
	}
	n, ok := g.byNumber[number]
	return n, ok
}

// NodeByKey returns the graph node for a canonical key, if present.
func (g *Graph) NodeByKey(key string) (*Node, bool) {
	if g == nil || g.byKey == nil {
		return nil, false
	}
	n, ok := g.byKey[key]
	return n, ok
}

// SummaryByNumber returns the compact per-issue dependency summary for board API enrichment.
func (g *Graph) SummaryByNumber() map[int]IssueSummary {
	out := make(map[int]IssueSummary)
	if g == nil {
		return out
	}
	for num, n := range g.byNumber {
		if len(n.BlockedBy) == 0 && len(n.Blocks) == 0 && !n.IsBlocked && !n.InCycle && !n.OnCriticalPath {
			continue
		}
		out[num] = IssueSummary{
			BlockedBy:      n.BlockedBy,
			Blocks:         n.Blocks,
			OpenBlockers:   n.OpenBlockers,
			IsBlocked:      n.IsBlocked,
			InCycle:        n.InCycle,
			OnCriticalPath: n.OnCriticalPath,
		}
	}
	return out
}

var (
	codeFenceRE  = regexp.MustCompile("(?s)```.*?```")
	inlineCodeRE = regexp.MustCompile("`[^`]*`")
	// Matches dependency directive clauses in issue bodies/comments.
	// Group 1: directive keyword, Group 2: remainder of the clause up to sentence break or newline.
	depClauseRE = regexp.MustCompile(`(?i)\b(blocked\s+by|depends\s+on|dependent\s+on|waiting\s+on|requires|after|blocks|blocking|unblocks)\b\s*:?\s*([^\n.;]+)`)
	issueRefRE  = regexp.MustCompile(`(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?#([1-9][0-9]*)`)
)

// ParseBody extracts structured BlockedBy and Blocks references from issue Markdown text.
func ParseBody(currentRepo, body string) (blockedBy []Ref, blocks []Ref) {
	if strings.TrimSpace(body) == "" {
		return nil, nil
	}
	cleaned := codeFenceRE.ReplaceAllString(body, "\n")
	cleaned = inlineCodeRE.ReplaceAllString(cleaned, " ")

	seenIn := make(map[string]struct{})
	seenOut := make(map[string]struct{})

	for _, line := range strings.Split(cleaned, "\n") {
		matches := depClauseRE.FindAllStringSubmatch(line, -1)
		for _, m := range matches {
			kw := strings.ToLower(strings.Join(strings.Fields(m[1]), " "))
			tail := m[2]
			refs := issueRefRE.FindAllStringSubmatch(tail, -1)
			if len(refs) == 0 {
				continue
			}
			isOutbound := kw == "blocks" || kw == "blocking" || kw == "unblocks"
			for _, rm := range refs {
				num, err := strconv.Atoi(rm[2])
				if err != nil || num <= 0 {
					continue
				}
				ref := Ref{Repo: strings.TrimSpace(rm[1]), Number: num}
				key := ref.Key(currentRepo)
				if isOutbound {
					if _, ok := seenOut[key]; !ok {
						seenOut[key] = struct{}{}
						blocks = append(blocks, ref)
					}
				} else {
					if _, ok := seenIn[key]; !ok {
						seenIn[key] = struct{}{}
						blockedBy = append(blockedBy, ref)
					}
				}
			}
		}
	}
	return blockedBy, blocks
}

// Build constructs the full dependency graph, topological layers, cycle report, and critical path from a board.
func Build(board github.Board) *Graph {
	repoSlug := strings.TrimSpace(board.Repo.Slug)
	g := &Graph{
		Repo:     repoSlug,
		byKey:    make(map[string]*Node),
		byNumber: make(map[int]*Node),
	}

	type issueEntry struct {
		issue github.Issue
		lane  string
		state string
	}

	entries := make(map[int]issueEntry)
	addIssue := func(iss github.Issue, fallbackLane string) {
		if iss.Number <= 0 {
			return
		}
		st := normalizeState(iss)
		lane := detectLane(iss, fallbackLane, st)
		if prev, exists := entries[iss.Number]; exists {
			// Prefer richer body/metadata if duplicated across sections.
			if prev.issue.Body == "" && iss.Body != "" {
				entries[iss.Number] = issueEntry{issue: iss, lane: lane, state: st}
			}
			return
		}
		entries[iss.Number] = issueEntry{issue: iss, lane: lane, state: st}
	}

	for _, sec := range board.Sections {
		secLane := sectionLane(sec.Title)
		for _, iss := range sec.Issues {
			addIssue(iss, secLane)
		}
		for _, sub := range sec.Sections {
			for _, iss := range sub.Issues {
				addIssue(iss, secLane)
			}
		}
	}
	for _, iss := range board.ClosedIssues {
		if iss.State == "" {
			iss.State = "closed"
		}
		addIssue(iss, "done")
	}

	// Create local nodes first.
	for _, e := range entries {
		key := fmt.Sprintf("#%d", e.issue.Number)
		labels := make([]string, 0, len(e.issue.Labels))
		for _, l := range e.issue.Labels {
			labels = append(labels, l.Name)
		}
		ms := ""
		if e.issue.Milestone != nil {
			ms = e.issue.Milestone.Title
		}
		n := &Node{
			Key:       key,
			Repo:      repoSlug,
			Number:    e.issue.Number,
			Title:     e.issue.Title,
			State:     e.state,
			Lane:      e.lane,
			URL:       e.issue.URL,
			Milestone: ms,
			Labels:    labels,
		}
		g.byKey[key] = n
		g.byNumber[e.issue.Number] = n
	}

	// Ensure referenced nodes exist (closed local refs not in Done window or cross-repo external refs).
	ensureRefNode := func(ref Ref) *Node {
		key := ref.Key(repoSlug)
		if existing, ok := g.byKey[key]; ok {
			return existing
		}
		isCrossRepo := ref.Repo != "" && !strings.EqualFold(ref.Repo, repoSlug)
		state := "closed"
		lane := "done"
		title := fmt.Sprintf("Resolved issue #%d", ref.Number)
		targetRepo := repoSlug
		if isCrossRepo {
			state = "external"
			lane = "external"
			title = fmt.Sprintf("External %s#%d", ref.Repo, ref.Number)
			targetRepo = ref.Repo
		}
		n := &Node{
			Key:    key,
			Repo:   targetRepo,
			Number: ref.Number,
			Title:  title,
			State:  state,
			Lane:   lane,
		}
		g.byKey[key] = n
		return n
	}

	// Build directed edges: from (blocker) -> to (dependent).
	edgeSet := make(map[string]Edge)
	addEdge := func(fromKey, toKey string) {
		if fromKey == "" || toKey == "" || fromKey == toKey {
			return
		}
		ek := fromKey + "->" + toKey
		if _, exists := edgeSet[ek]; exists {
			return
		}
		fromNode := g.byKey[fromKey]
		resolved := fromNode != nil && fromNode.State == "closed"
		edgeSet[ek] = Edge{From: fromKey, To: toKey, Resolved: resolved}
	}

	for _, e := range entries {
		selfKey := fmt.Sprintf("#%d", e.issue.Number)
		blockedBy, blocks := ParseBody(repoSlug, e.issue.Body)
		for _, ref := range blockedBy {
			target := ensureRefNode(ref)
			addEdge(target.Key, selfKey)
		}
		for _, ref := range blocks {
			target := ensureRefNode(ref)
			addEdge(selfKey, target.Key)
		}
	}

	// Populate adjacency lists on nodes.
	adj := make(map[string][]string)
	inAdj := make(map[string][]string)
	for _, edge := range edgeSet {
		adj[edge.From] = append(adj[edge.From], edge.To)
		inAdj[edge.To] = append(inAdj[edge.To], edge.From)
	}
	for k := range adj {
		sort.Strings(adj[k])
	}
	for k := range inAdj {
		sort.Strings(inAdj[k])
	}
	for key, n := range g.byKey {
		n.Blocks = adj[key]
		n.BlockedBy = inAdj[key]
		for _, blockerKey := range n.BlockedBy {
			if b, ok := g.byKey[blockerKey]; ok && b.State == "open" {
				n.OpenBlockers = append(n.OpenBlockers, blockerKey)
			}
		}
		n.IsBlocked = n.State == "open" && len(n.OpenBlockers) > 0
	}

	// Detect cycles via deterministic DFS.
	cycles, _, _ := detectCycles(g.byKey, adj)
	// Only report cycles that involve at least one open issue (ignore historical closed-only cross-references).
	openCycles := make([][]string, 0, len(cycles))
	openCycleNodes := make(map[string]bool)
	openCycleEdges := make(map[string]bool)
	for _, cyc := range cycles {
		hasOpen := false
		for _, k := range cyc {
			if n, ok := g.byKey[k]; ok && n.State == "open" {
				hasOpen = true
				break
			}
		}
		if !hasOpen {
			continue
		}
		openCycles = append(openCycles, cyc)
		for i := 0; i < len(cyc)-1; i++ {
			openCycleNodes[cyc[i]] = true
			openCycleEdges[cyc[i]+"->"+cyc[i+1]] = true
		}
		openCycleNodes[cyc[len(cyc)-1]] = true
	}
	g.Cycles = openCycles
	for ck := range openCycleNodes {
		if n, ok := g.byKey[ck]; ok {
			n.InCycle = true
		}
	}

	// Assign topological layers (0 = root blockers, increasing rightward).
	assignLayers(g.byKey, adj, inAdj)

	// Compute longest open critical path (ignoring cyclic edges).
	critPath, critNodes, critEdges := computeCriticalPath(g.byKey, adj, openCycleEdges)
	g.CriticalPath = critPath
	for ck := range critNodes {
		if n, ok := g.byKey[ck]; ok {
			n.OnCriticalPath = true
		}
	}

	// Materialize sorted edges.
	g.Edges = make([]Edge, 0, len(edgeSet))
	for ek, edge := range edgeSet {
		if openCycleEdges[ek] {
			edge.InCycle = true
		}
		if critEdges[ek] {
			edge.OnCriticalPath = true
		}
		g.Edges = append(g.Edges, edge)
	}
	sort.Slice(g.Edges, func(i, j int) bool {
		if g.Edges[i].From != g.Edges[j].From {
			return g.Edges[i].From < g.Edges[j].From
		}
		return g.Edges[i].To < g.Edges[j].To
	})

	// Materialize sorted nodes & stats.
	g.Nodes = make([]Node, 0, len(g.byKey))
	for _, n := range g.byKey {
		g.Nodes = append(g.Nodes, *n)
		if n.State != "external" && g.byNumber[n.Number] == n {
			g.Stats.TotalIssues++
			if n.State == "open" {
				g.Stats.OpenIssues++
				if n.IsBlocked {
					g.Stats.BlockedIssues++
				} else {
					g.Stats.ReadyIssues++
				}
			}
		}
		if len(n.BlockedBy) > 0 || len(n.Blocks) > 0 {
			g.Stats.ConnectedIssues++
		}
	}
	sort.Slice(g.Nodes, func(i, j int) bool {
		if g.Nodes[i].Layer != g.Nodes[j].Layer {
			return g.Nodes[i].Layer < g.Nodes[j].Layer
		}
		if g.Nodes[i].Number != g.Nodes[j].Number {
			return g.Nodes[i].Number < g.Nodes[j].Number
		}
		return g.Nodes[i].Key < g.Nodes[j].Key
	})
	// Refresh pointers into the final slice so NodeByNumber/NodeByKey remain consistent.
	g.byKey = make(map[string]*Node, len(g.Nodes))
	g.byNumber = make(map[int]*Node, len(g.Nodes))
	for i := range g.Nodes {
		n := &g.Nodes[i]
		g.byKey[n.Key] = n
		if strings.EqualFold(n.Repo, repoSlug) && strings.HasPrefix(n.Key, "#") {
			g.byNumber[n.Number] = n
		}
	}

	g.Stats.EdgeCount = len(g.Edges)
	g.Stats.CycleCount = len(g.Cycles)
	g.Stats.CriticalPathLen = len(g.CriticalPath)
	return g
}

func normalizeState(iss github.Issue) string {
	if strings.EqualFold(iss.State, "closed") || strings.TrimSpace(iss.ClosedAt) != "" {
		return "closed"
	}
	return "open"
}

func sectionLane(title string) string {
	switch strings.ToLower(strings.TrimSpace(title)) {
	case "backlog":
		return "backlog"
	case "in progress", "in-progress":
		return "in-progress"
	case "review":
		return "review"
	case "done":
		return "done"
	default:
		return ""
	}
}

func detectLane(iss github.Issue, fallback, st string) string {
	if st == "closed" {
		return "done"
	}
	for _, l := range iss.Labels {
		switch strings.ToLower(l.Name) {
		case github.InProgressLabel:
			return "in-progress"
		case github.ReviewLabel:
			return "review"
		}
	}
	if fallback != "" {
		return fallback
	}
	return "backlog"
}

func detectCycles(nodes map[string]*Node, adj map[string][]string) ([][]string, map[string]bool, map[string]bool) {
	keys := make([]string, 0, len(nodes))
	for k := range nodes {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	color := make(map[string]int, len(nodes)) // 0=unvisited, 1=visiting, 2=done
	stack := make([]string, 0)
	pos := make(map[string]int)

	var cycles [][]string
	cycleNodes := make(map[string]bool)
	cycleEdges := make(map[string]bool)
	seenCycles := make(map[string]bool)

	var dfs func(u string)
	dfs = func(u string) {
		color[u] = 1
		pos[u] = len(stack)
		stack = append(stack, u)
		for _, v := range adj[u] {
			switch color[v] {
			case 0:
				dfs(v)
			case 1:
				start := pos[v]
				cyc := append([]string(nil), stack[start:]...)
				cyc = append(cyc, v)
				sig := strings.Join(cyc, "->")
				if !seenCycles[sig] {
					seenCycles[sig] = true
					cycles = append(cycles, cyc)
				}
				for i := 0; i < len(cyc)-1; i++ {
					cycleNodes[cyc[i]] = true
					cycleEdges[cyc[i]+"->"+cyc[i+1]] = true
				}
				cycleNodes[v] = true
			}
		}
		stack = stack[:len(stack)-1]
		delete(pos, u)
		color[u] = 2
	}

	for _, k := range keys {
		if color[k] == 0 {
			dfs(k)
		}
	}
	return cycles, cycleNodes, cycleEdges
}

func assignLayers(nodes map[string]*Node, adj, inAdj map[string][]string) {
	inDeg := make(map[string]int, len(nodes))
	for k := range nodes {
		inDeg[k] = len(inAdj[k])
	}

	queue := make([]string, 0)
	for k, d := range inDeg {
		if d == 0 {
			queue = append(queue, k)
		}
	}
	sort.Strings(queue)

	processed := make(map[string]bool, len(nodes))
	for len(processed) < len(nodes) {
		if len(queue) == 0 {
			// Cycle break: pick lexicographically smallest unprocessed node with smallest remaining in-degree.
			best := ""
			bestDeg := 1 << 30
			for k := range nodes {
				if processed[k] {
					continue
				}
				if inDeg[k] < bestDeg || (inDeg[k] == bestDeg && (best == "" || k < best)) {
					best = k
					bestDeg = inDeg[k]
				}
			}
			if best == "" {
				break
			}
			queue = append(queue, best)
		}
		u := queue[0]
		queue = queue[1:]
		if processed[u] {
			continue
		}
		processed[u] = true
		uLayer := nodes[u].Layer
		for _, v := range adj[u] {
			if processed[v] {
				continue
			}
			if uLayer+1 > nodes[v].Layer {
				nodes[v].Layer = uLayer + 1
			}
			inDeg[v]--
			if inDeg[v] <= 0 {
				queue = append(queue, v)
				sort.Strings(queue)
			}
		}
	}
}

func computeCriticalPath(nodes map[string]*Node, adj map[string][]string, cycleEdges map[string]bool) ([]string, map[string]bool, map[string]bool) {
	memoLen := make(map[string]int)
	memoNext := make(map[string]string)

	var bestFrom func(u string) int
	bestFrom = func(u string) int {
		if v, ok := memoLen[u]; ok {
			return v
		}
		best := 1
		nextKey := ""
		for _, v := range adj[u] {
			if cycleEdges[u+"->"+v] {
				continue
			}
			vn := nodes[v]
			if vn == nil || vn.State != "open" {
				continue
			}
			cand := 1 + bestFrom(v)
			if cand > best || (cand == best && (nextKey == "" || v < nextKey)) {
				best = cand
				nextKey = v
			}
		}
		memoLen[u] = best
		memoNext[u] = nextKey
		return best
	}

	keys := make([]string, 0, len(nodes))
	for k, n := range nodes {
		if n.State == "open" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	bestStart := ""
	bestLen := 0
	for _, k := range keys {
		l := bestFrom(k)
		if l > bestLen {
			bestLen = l
			bestStart = k
		}
	}

	if bestLen < 2 || bestStart == "" {
		return nil, map[string]bool{}, map[string]bool{}
	}

	path := make([]string, 0, bestLen)
	critNodes := make(map[string]bool, bestLen)
	critEdges := make(map[string]bool, bestLen)
	cur := bestStart
	for cur != "" {
		path = append(path, cur)
		critNodes[cur] = true
		nxt := memoNext[cur]
		if nxt != "" {
			critEdges[cur+"->"+nxt] = true
		}
		cur = nxt
	}
	return path, critNodes, critEdges
}

// RenderOptions configures CLI graphical rendering of the dependency graph.
type RenderOptions struct {
	ASCII       bool
	BlockedOnly bool
	AllNodes    bool
	MaxTitleLen int
}

// RenderCLI renders a graphical Unicode or ASCII terminal dependency graph with critical-path and cycle diagnostics.
func RenderCLI(g *Graph, opts RenderOptions) string {
	if g == nil {
		return ""
	}
	maxTitle := opts.MaxTitleLen
	if maxTitle <= 0 {
		maxTitle = 56
	}

	arrow := "──▶"
	branchMid := "├──▶ "
	branchEnd := "└──▶ "
	pipe := "│    "
	spacer := "     "
	symOpen := "●"
	symClosed := "✓"
	symExt := "◇"
	symBlocked := "[BLOCKED]"
	symCrit := "★"
	symCycle := "⟳"
	ruleChar := "─"
	if opts.ASCII {
		arrow = "-->"
		branchMid = "|--> "
		branchEnd = "`--> "
		pipe = "|    "
		spacer = "     "
		symOpen = "*"
		symClosed = "x"
		symExt = "~"
		symBlocked = "[BLOCKED]"
		symCrit = "[CRIT]"
		symCycle = "[CYCLE]"
		ruleChar = "-"
	}

	var b strings.Builder
	repoTitle := g.Repo
	if repoTitle == "" {
		repoTitle = "(local repository)"
	}
	header := fmt.Sprintf("GitJeera Dependency Graph · %s", repoTitle)
	if opts.ASCII {
		header = fmt.Sprintf("GitJeera Dependency Graph - %s", repoTitle)
	}
	b.WriteString(header + "\n")
	b.WriteString(strings.Repeat(ruleChar, max(44, len(header))) + "\n")
	b.WriteString(fmt.Sprintf(
		"Open: %d  |  Blocked: %d  |  Ready: %d  |  Edges: %d  |  Critical Path: %d",
		g.Stats.OpenIssues, g.Stats.BlockedIssues, g.Stats.ReadyIssues, g.Stats.EdgeCount, g.Stats.CriticalPathLen,
	))
	if g.Stats.CycleCount > 0 {
		b.WriteString(fmt.Sprintf("  |  Cycles: %d", g.Stats.CycleCount))
	}
	b.WriteString("\n\n")

	if len(g.CriticalPath) >= 2 {
		b.WriteString(fmt.Sprintf("Critical Path (%s):\n  ", symCrit))
		parts := make([]string, 0, len(g.CriticalPath))
		for _, k := range g.CriticalPath {
			parts = append(parts, k)
		}
		b.WriteString(strings.Join(parts, " "+arrow+" ") + "\n\n")
	}

	if len(g.Cycles) > 0 {
		b.WriteString(fmt.Sprintf("Cycle Warnings (%s):\n", symCycle))
		for _, cyc := range g.Cycles {
			b.WriteString("  " + strings.Join(cyc, " "+arrow+" ") + "\n")
		}
		b.WriteString("\n")
	}

	formatNode := func(n *Node) string {
		sym := symOpen
		switch n.State {
		case "closed":
			sym = symClosed
		case "external":
			sym = symExt
		}
		var tags []string
		if n.IsBlocked {
			tags = append(tags, symBlocked)
		}
		if n.InCycle {
			tags = append(tags, symCycle)
		}
		if n.OnCriticalPath {
			tags = append(tags, symCrit)
		}
		if n.Lane != "" && n.Lane != "external" {
			tags = append(tags, "["+n.Lane+"]")
		}
		tagStr := ""
		if len(tags) > 0 {
			tagStr = " " + strings.Join(tags, " ")
		}
		title := truncateText(n.Title, maxTitle)
		return fmt.Sprintf("%s %s%s  %s", sym, n.Key, tagStr, title)
	}

	if opts.BlockedOnly {
		b.WriteString("Blocked Issues:\n")
		found := false
		for i := range g.Nodes {
			n := &g.Nodes[i]
			if !n.IsBlocked {
				continue
			}
			found = true
			b.WriteString("  " + formatNode(n) + "\n")
			b.WriteString(fmt.Sprintf("      blocked by: %s\n", strings.Join(n.OpenBlockers, ", ")))
		}
		if !found {
			b.WriteString("  (none — all open issues are unblocked)\n")
		}
		return b.String()
	}

	if len(g.Edges) == 0 {
		b.WriteString("No dependency links found in open issue descriptions.\n")
		b.WriteString("Tip: add `Blocked by #123`, `Depends on #45`, or `Blocks #78` to issue bodies.\n")
		if opts.AllNodes && len(g.Nodes) > 0 {
			b.WriteString("\nUnblocked Issues:\n")
			for i := range g.Nodes {
				if g.Nodes[i].State == "open" {
					b.WriteString("  " + formatNode(&g.Nodes[i]) + "\n")
				}
			}
		}
		return b.String()
	}

	// Helper to check if a root subtree contains at least one open issue.
	hasOpenDescendant := func(start string) bool {
		visited := map[string]bool{}
		q := []string{start}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			if visited[cur] {
				continue
			}
			visited[cur] = true
			n, ok := g.NodeByKey(cur)
			if !ok {
				continue
			}
			if n.State == "open" {
				return true
			}
			q = append(q, n.Blocks...)
		}
		return false
	}

	// Render connected dependency trees starting from roots (nodes with Blocks and no BlockedBy),
	// plus any cyclic components with no root.
	rendered := make(map[string]bool)
	expanded := make(map[string]bool)
	var renderTree func(key, prefix string, isLast bool, isRoot bool, pathSeen map[string]bool)
	renderTree = func(key, prefix string, isLast bool, isRoot bool, pathSeen map[string]bool) {
		n, ok := g.NodeByKey(key)
		if !ok {
			return
		}
		rendered[key] = true
		connector := ""
		nextPrefix := prefix
		if !isRoot {
			if isLast {
				connector = branchEnd
				nextPrefix = prefix + spacer
			} else {
				connector = branchMid
				nextPrefix = prefix + pipe
			}
		}
		if pathSeen[key] {
			b.WriteString(fmt.Sprintf("%s%s%s %s (cycle ref)\n", prefix, connector, symCycle, key))
			return
		}
		if expanded[key] && len(n.Blocks) > 0 {
			b.WriteString(prefix + connector + formatNode(n) + " (expanded above)\n")
			return
		}
		b.WriteString(prefix + connector + formatNode(n) + "\n")
		expanded[key] = true

		nextSeen := make(map[string]bool, len(pathSeen)+1)
		for k, v := range pathSeen {
			nextSeen[k] = v
		}
		nextSeen[key] = true

		for idx, child := range n.Blocks {
			renderTree(child, nextPrefix, idx == len(n.Blocks)-1, false, nextSeen)
		}
	}

	b.WriteString("Dependency Graph (blocker " + arrow + " dependent):\n")
	var roots []string
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if len(n.Blocks) > 0 && len(n.BlockedBy) == 0 {
			if opts.AllNodes || hasOpenDescendant(n.Key) {
				roots = append(roots, n.Key)
			}
		}
	}
	for _, r := range roots {
		renderTree(r, "  ", true, true, map[string]bool{})
	}
	// Render any connected nodes inside pure cycles not reached from a root.
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if (len(n.Blocks) > 0 || len(n.BlockedBy) > 0) && !rendered[n.Key] && (opts.AllNodes || n.State == "open") {
			renderTree(n.Key, "  ", true, true, map[string]bool{})
		}
	}

	if opts.AllNodes {
		var standalone []*Node
		for i := range g.Nodes {
			n := &g.Nodes[i]
			if n.State == "open" && len(n.Blocks) == 0 && len(n.BlockedBy) == 0 {
				standalone = append(standalone, n)
			}
		}
		if len(standalone) > 0 {
			b.WriteString("\nStandalone Ready Issues (no dependencies):\n")
			for _, n := range standalone {
				b.WriteString("  " + formatNode(n) + "\n")
			}
		}
	}

	return b.String()
}

func truncateText(s string, maxLen int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	return string(runes[:maxLen-1]) + "…"
}
