package tools

import "testing"

func TestRunInfoAccessorsAcceptNil(t *testing.T) {
	var run *RunInfo
	if run.MessagesPath() != "" {
		t.Fatalf("nil RunInfo reported a messages path")
	}
	if (&RunInfo{}).MessagesPath() != "" {
		t.Fatalf("zero RunInfo reported a messages path")
	}
	var subagent *SubagentRunInfo
	if subagent.Dir() != "" || (&SubagentRunInfo{}).Dir() != "" {
		t.Fatalf("an unset run folder was reported")
	}
	var round *RoundInfo
	if round.Routes() != nil || (&RoundInfo{}).Routes() != nil {
		t.Fatalf("a round without routes reported some")
	}
}

func TestRunInfoAccessorsReadLazily(t *testing.T) {
	dir := ""
	subagent := &SubagentRunInfo{RunDir: func() string { return dir }}
	if subagent.Dir() != "" {
		t.Fatalf("folder reported before it exists")
	}
	dir = "/runs/one"
	if subagent.Dir() != "/runs/one" {
		t.Fatalf("folder not read at call time: %q", subagent.Dir())
	}
	calls := 0
	round := &RoundInfo{ToolRoutes: func() []RouteDefinition { calls++; return []RouteDefinition{{Lazy: true}} }}
	if calls != 0 {
		t.Fatalf("routes computed before they were asked for")
	}
	if got := round.Routes(); len(got) != 1 || !got[0].Lazy || calls != 1 {
		t.Fatalf("routes = %v after %d calls", got, calls)
	}
}

func TestForNestedSharesRunAndRound(t *testing.T) {
	run, round := &RunInfo{SessionName: "s"}, &RoundInfo{PromptText: "p"}
	nested := ExecutionContext{Run: run, Round: round}.ForNested()
	if nested.Run != run || nested.Round != round {
		t.Fatalf("a nested call lost the run or round info: %+v", nested)
	}
}
