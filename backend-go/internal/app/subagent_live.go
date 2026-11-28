package app

import (
	"path/filepath"
	"sync"

	"jad/backend-go/internal/webui"
)

// subagentLiveRegistry holds the live step (webui.SubagentLiveStep) of every child that is
// running, by its storage directory and call id, the two the subagent route finds a child
// by. A child is in it from just before its run starts until the run returns.
type subagentLiveRegistry struct {
	mu      sync.Mutex
	entries map[string]*webui.SubagentLiveStep
}

var liveSubagentSteps = &subagentLiveRegistry{entries: map[string]*webui.SubagentLiveStep{}}

func subagentLiveKey(root, callID string) string {
	return filepath.Clean(root) + "\x00" + callID
}

// register starts following the child behind callID in root and returns its live step and
// the function that ends it. A child without both, or whose key another running child
// holds already (two calls with one id cannot be told apart by the route either), gets a
// nil step, which ignores what it is given, and a no-op end.
func (r *subagentLiveRegistry) register(root, callID string, limits webui.SubagentLimits) (*webui.SubagentLiveStep, func()) {
	if root == "" || callID == "" {
		return nil, func() {}
	}
	key := subagentLiveKey(root, callID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.entries[key]; taken {
		return nil, func() {}
	}
	live := webui.NewSubagentLiveStep(limits)
	r.entries[key] = live
	return live, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.entries[key] == live {
			delete(r.entries, key)
		}
	}
}

// lookup is the live step of the running child behind callID in root, nil when there is none.
func (r *subagentLiveRegistry) lookup(root, callID string) *webui.SubagentLiveStep {
	if root == "" || callID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entries[subagentLiveKey(root, callID)]
}
