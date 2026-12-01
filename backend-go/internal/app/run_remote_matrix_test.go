package app

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/remoteapi"
)

// AGENT-03 (design_unified_agent_runs.md §6): the nesting matrix through a remote hop. A chain of
// runs goes from workspace a of one server to workspace b and back through the server's own
// remote entries (the loop of remote_loop_test.go), so every hop is a real remote request with
// its own token and hop count. A node is persistent (P: a profile run, reached by profile_message)
// or ephemeral (E: a sub-agent run of the relay agent, reached by the subagent tool with a
// remote agent). Each pair of kinds goes through the hop at depth 1 and 2, at the hop cap (3 hops
// are allowed) and one past it, where the call is refused before the target runs.

const (
	matrixLeaf   = "LEAF-DONE"
	matrixBroken = "BROKEN"
)

// matrixToolset gives every profile profile_message and the subagent tool with the relay agent,
// which may use both: the relay is the ephemeral node of a chain.
const matrixToolset = `{"native":{"profile_message":{"max_chain":8},"async":{},"subagent":{"agents":{"relay":{"description":"Relays a task.","tools":["profile_message","subagent"]}}}},"mcp":{}}`

var matrixNode = regexp.MustCompile(`NODE-(\d+)`)

// matrixChain is the provider of one chain: kinds[k] is the kind of node k ('P' or 'E'). Node k
// runs on profile p(k+1) (p1 for node 4 too, as the loop of the server closes on p1), in workspace a for
// an even k and b for an odd one. A node that has a next node calls it; a node without one
// answers the leaf text. A node answers the leaf text when the result of its call holds it or the
// hop limit, and BROKEN otherwise.
type matrixChain struct {
	kinds []byte
	mu    sync.Mutex
	// ran is the nodes a request started (a request without a tool result and with their marker),
	// final what each node answered after its call, limit the nodes whose call was refused at the hop limit.
	ran   map[int]int
	final map[int]string
	limit map[int]bool
}

func newMatrixChain(kinds string) *matrixChain {
	return &matrixChain{kinds: []byte(kinds), ran: map[int]int{}, final: map[int]string{}, limit: map[int]bool{}}
}

// call is the call node k makes to node k+1, through the binding of the other workspace.
func (c *matrixChain) call(k int) string {
	binding := "self-b"
	if k%2 == 1 {
		binding = "self-a"
	}
	profile := fmt.Sprintf("dev/p%d", (k+1)%4+1)
	marker := fmt.Sprintf("NODE-%d", k+1)
	if c.kinds[k+1] == 'E' {
		return layoutCall(fmt.Sprintf("call-%d", k+1), "subagent", map[string]any{"agent": "remote:" + binding + "/s1/" + profile + "/relay", "task": marker})
	}
	return layoutCall(fmt.Sprintf("call-%d", k+1), "profile_message", map[string]any{"profile": "remote:" + binding + "/s1/" + profile, "message": marker, "wait_ms": 20000})
}

func (c *matrixChain) serve(w http.ResponseWriter, _ *http.Request, raw []byte) {
	body := string(raw)
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + matrixBroken + `"}]}`
	node := -1
	for _, found := range matrixNode.FindAllStringSubmatch(body, -1) {
		if k, _ := strconv.Atoi(found[1]); node < 0 || k < node {
			node = k
		}
	}
	if node >= 0 {
		answered := strings.Contains(body, "function_call_output")
		c.mu.Lock()
		switch {
		case !answered:
			c.ran[node]++
		default:
			if strings.Contains(body, "remote_hop_limit") {
				c.limit[node] = true
			}
		}
		c.mu.Unlock()
		text := matrixBroken
		switch {
		case !answered && node+1 < len(c.kinds):
			item = c.call(node)
			text = ""
		case !answered:
			text = matrixLeaf
		case strings.Contains(body, matrixLeaf) || strings.Contains(body, "remote_hop_limit"):
			text = matrixLeaf
		}
		if text != "" {
			item = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}`
			if answered {
				c.mu.Lock()
				c.final[node] = text
				c.mu.Unlock()
			}
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []string{
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.completed","response":{"id":"r1","status":"completed","model":"gpt-test","output":[]}}`,
		"[DONE]",
	} {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

// runMatrixChain starts node 0 over the remote API (a message for a persistent root, a sub-agent
// for an ephemeral one) and waits for it to end.
func runMatrixChain(t *testing.T, kinds string) (*matrixChain, map[string]any) {
	t.Helper()
	chain := newMatrixChain(kinds)
	loop := &remoteLoop{provider: chain.serve, subagent: true, toolset: matrixToolset}
	w := startRemoteWorkspacesWith(t, loopRows(), loop)
	path, body := "/messages", map[string]any{"session": "a:s1", "profile": "dev/p1", "message": "NODE-0", "request_id": "req-mtx-00001"}
	if kinds[0] == 'E' {
		path, body = "/subagents", map[string]any{"session": "a:s1", "profile": "dev/p1", "agent": "relay", "task": "NODE-0", "request_id": "req-mtx-00001"}
	}
	status, started := w.call(t, "POST", remoteapi.Prefix+path, remoteTestSecret, body)
	if status != http.StatusAccepted {
		t.Fatalf("start the chain %s: %d %v", kinds, status, started)
	}
	return chain, w.waitDone(t, started["id"].(string))
}

func TestRemoteNestingMatrixRunsEveryPairOfKindsThroughRemoteHops(t *testing.T) {
	pairs := []struct{ name, from, to string }{
		{"ephemeral to remote ephemeral", "E", "E"},
		{"ephemeral to remote persistent", "E", "P"},
		{"persistent to remote ephemeral", "P", "E"},
		{"persistent to remote persistent", "P", "P"},
	}
	// hops is the number of remote hops the chain tries: 1 and 2, the cap (3 are allowed) and
	// one more, whose call is refused at the hop limit.
	for _, pair := range pairs {
		for _, hops := range []int{1, 2, 3, 4} {
			kinds := make([]byte, 0, hops+1)
			for k := 0; k <= hops; k++ {
				kind := pair.from
				if k%2 == 1 {
					kind = pair.to
				}
				kinds = append(kinds, kind[0])
			}
			t.Run(fmt.Sprintf("%s/%d hops", pair.name, hops), func(t *testing.T) {
				chain, done := runMatrixChain(t, string(kinds))
				allowed := min(hops, 3)
				if done["state"] != "done" {
					t.Fatalf("the root did not end done: %v", done)
				}
				chain.mu.Lock()
				defer chain.mu.Unlock()
				for k := 0; k <= allowed; k++ {
					if chain.ran[k] != 1 {
						t.Errorf("node %d (%c) ran %d times, want once: %v", k, kinds[k], chain.ran[k], chain.ran)
					}
				}
				for k := range chain.ran {
					if k > allowed {
						t.Errorf("node %d ran past the hop cap: %v", k, chain.ran)
					}
				}
				for k := 0; k < allowed; k++ {
					if chain.final[k] != matrixLeaf {
						t.Errorf("node %d answered %q after its call, want %q (the leaf's answer comes back through every hop): %v", k, chain.final[k], matrixLeaf, chain.final)
					}
				}
				var refused []int
				for k := range chain.limit {
					refused = append(refused, k)
				}
				switch {
				case hops <= 3 && len(refused) != 0:
					t.Errorf("a call was refused at the hop limit within the cap: %v", refused)
				case hops > 3 && (len(refused) != 1 || refused[0] != 3):
					t.Errorf("want the call of node 3 refused at the hop limit before the target ran, got %v", refused)
				}
			})
		}
	}
}
