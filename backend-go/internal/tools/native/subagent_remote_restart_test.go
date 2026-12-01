package native

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// remoteRunCallOf is remoteCallOf with the remote run id the remote API minted on the context too.
func remoteRunCallOf(t *testing.T, catalog *tools.Catalog, caller, remoteID, arguments string, depth int) string {
	t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_r", "name": "subagent", "arguments": arguments})
	ctx := WithRemoteRunID(WithRemoteCaller(context.Background(), caller), remoteID)
	raw, err := catalog.ExecuteFunctionCall(ctx, call, tools.ExecutionContext{WorkspaceRoot: "/work", SessionDir: "/sess", SessionKey: testSessionKey, AgentDepth: depth})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output
}

// A run a remote caller started keeps its remote run id in its manifest; a restarted manager lists
// it among its restored remote runs, with its owner and identity, and the same caller resumes it.
// A local run, and a local call that carries an id but no caller, record none and are not listed.
// A child still cannot resume the restored run: resume_in_child comes before any identity check.
func TestRestoredRemoteRunKeepsItsRemoteIDAcrossARestart(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	remoteRunCallOf(t, catalog, "remote:tok1", "rr_0123456789abcdef", `{"task":"first","agent":"explore","wait_ms":5000}`, 0)
	remoteRunCallOf(t, catalog, "", "rr_fedcba9876543210", `{"task":"local","agent":"explore","wait_ms":5000}`, 0)
	var remote, local string
	for _, run := range manager.list(testSessionKey) {
		if manager.byID(run.id).caller != "" {
			remote = run.id
		} else {
			local = run.id
		}
	}
	if remote == "" || local == "" {
		t.Fatalf("runs: remote %q local %q", remote, local)
	}
	if got := manifestOf(t, root, remote).RemoteID; got != "rr_0123456789abcdef" {
		t.Fatalf("the remote run's manifest keeps remote id %q", got)
	}
	if got := manifestOf(t, root, local).RemoteID; got != "" {
		t.Fatalf("a local call recorded remote id %q", got)
	}
	if runs := manager.RestoredRemoteRuns(); len(runs) != 0 {
		t.Fatalf("runs this manager started are listed as restored: %+v", runs)
	}
	_ = manager.Close()

	restartedCatalog, restarted := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	runs := restarted.RestoredRemoteRuns()
	if len(runs) != 1 || runs[0].RemoteID != "rr_0123456789abcdef" || runs[0].ID != remote || runs[0].Owner != testSessionKey || !restarted.Retains(runs[0].Identity) {
		t.Fatalf("restored remote runs = %+v, want only %s under rr_0123456789abcdef owned by the session", runs, remote)
	}
	if out := remoteRunCallOf(t, restartedCatalog, "remote:tok1", "rr_0000000000000001", `{"task":"more","agent":"explore","resume":"`+remote+`"}`, 1); !strings.Contains(out, "resume_in_child") {
		t.Fatalf("a child resumed the restored remote run:\n%s", out)
	}
	if out := remoteRunCallOf(t, restartedCatalog, "remote:tok2", "rr_0000000000000002", `{"task":"more","agent":"explore","resume":"`+remote+`"}`, 0); !strings.Contains(out, "unknown_run") {
		t.Fatalf("another token resumed the restored remote run:\n%s", out)
	}
	out := remoteRunCallOf(t, restartedCatalog, "remote:tok1", "rr_0000000000000003", `{"task":"more","agent":"explore","resume":"`+remote+`","wait_ms":5000}`, 0)
	if v2HeadOf(t, out)["resumed_from"] != remote {
		t.Fatalf("the restored remote run was not resumed by its caller:\n%s", out)
	}
}
