package native

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"jad/backend-go/internal/asyncmgr"
)

// A run another profile's tool handed over has its handle on the caller's host, which then finds
// the run in this tool's manager; the runs that run starts in turn use their own tool's host, and
// a call without the mark uses this tool's own.
func TestCallHostIsTheCallersForAHandedOverRunOnly(t *testing.T) {
	newHost := func() *AsyncHost {
		host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), asyncmgr.DefaultConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		return host
	}
	own, caller := newHost(), newHost()
	tool := &subagentTool{async: own, manager: NewSubagentManager()}
	if host, _ := tool.callHost(context.Background()); host != own {
		t.Fatal("a call without the mark does not use the tool's own host")
	}
	host, rest := tool.callHost(withProfileCallHost(context.Background(), caller))
	if host != caller || !slices.Contains(caller.subagentManagers(), tool.manager) {
		t.Fatal("a handed-over call does not use the caller's host, or the caller's host does not find its runs")
	}
	if host, _ := tool.callHost(rest); host != own {
		t.Fatal("the mark reaches the runs the handed-over run starts")
	}
	if host, _ := tool.callHost(withProfileCallHost(context.Background(), nil)); host != nil {
		t.Fatal("a caller without an async host gets a handle")
	}
}
