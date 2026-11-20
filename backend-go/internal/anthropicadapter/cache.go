package anthropicadapter

import "jad/backend-go/internal/promptcache"

// applyCache places the prompt-caching breakpoints chosen in the config.
//
// Anthropic caches the prefix tools, system, messages up to each breakpoint and
// allows at most four of them. The four switches use at most four slots, so no
// combination can exceed the limit.
func applyCache(out *anthropicRequest, config *CacheConfig) {
	marker := &cacheControl{Type: "ephemeral", TTL: config.TTL}
	if config.Tools && len(out.Tools) > 0 {
		out.Tools[len(out.Tools)-1].CacheControl = marker
	}
	if config.System && len(out.System) > 0 {
		out.System[len(out.System)-1].CacheControl = marker
	}
	if config.History {
		if block := lastHistoryBlock(out.Messages); block != nil {
			block.CacheControl = marker
		}
	}
	if config.Automatic {
		out.CacheControl = marker
	}
}

// lastHistoryBlock returns the last block that carries conversation content
// and can hold a breakpoint. It skips text folded in from system or developer
// messages, mid-conversation system messages, thinking blocks (which cannot be
// marked) and empty text (which cannot be cached).
func lastHistoryBlock(messages []anthropicMessage) *anthropicBlock {
	for m := len(messages) - 1; m >= 0; m-- {
		if messages[m].Role == "system" {
			continue
		}
		for b := len(messages[m].Content) - 1; b >= 0; b-- {
			block := &messages[m].Content[b]
			if block.folded || !canCache(block) {
				continue
			}
			return block
		}
	}
	return nil
}

func canCache(block *anthropicBlock) bool {
	switch block.Type {
	case "thinking", "redacted_thinking":
		return false
	case "text":
		return block.Text != ""
	}
	return true
}

// makeCacheControl returns the cache_control marker for a TTL: "" and "5m" are the
// provider default, "1h" is the one-hour cache.
func makeCacheControl(ttl string) *cacheControl {
	if ttl == "1h" {
		return &cacheControl{Type: "ephemeral", TTL: ttl}
	}
	return &cacheControl{Type: "ephemeral"}
}

// cacheProvider is the cache manager plugin that serves this adapter.
const cacheProvider = "anthropic"

// ttlRank orders Anthropic TTLs (larger is longer) with the cache manager's own plugin.
func ttlRank(ttl string) int {
	plugin, ok := promptcache.LookupPlugin(cacheProvider)
	if !ok {
		return 0
	}
	return plugin.TTLOrder(ttl)
}

// applyCachePlan places the breakpoints the cache manager planned. A nil or disabled plan
// leaves the request unmarked. Standard mode sends the top-level cache_control. Advanced mode
// resolves each anchor to a block: the system slot to the last system block (or the last
// tool when there is no system), the others to the newest cacheable block that came from
// input[] at or before the anchor's index. Two anchors landing on one block share one
// marker with the longer TTL, so the request never carries more markers than anchors.
func applyCachePlan(out *anthropicRequest, plan *promptcache.Plan) {
	if plan == nil {
		return
	}
	switch plan.Mode {
	case promptcache.ModeStandard:
		out.CacheControl = makeCacheControl(plan.TTL)
	case promptcache.ModeAdvanced:
		// Pointers into out.Messages are taken here, after translation, so no append can
		// move them. System and tool markers go straight to their slices: those never
		// collide with a message block.
		marked := map[*anthropicBlock]string{}
		for _, anchor := range plan.Anchors {
			if anchor.Slot == promptcache.SlotSystem {
				markSystem(out, anchor.TTL)
				continue
			}
			block := blockAtOrBefore(out.Messages, anchor.Index)
			if block == nil {
				continue
			}
			if ttl, seen := marked[block]; !seen || ttlRank(anchor.TTL) > ttlRank(ttl) {
				marked[block] = anchor.TTL
			}
		}
		for block, ttl := range marked {
			block.CacheControl = makeCacheControl(ttl)
		}
	}
}

// markSystem marks the last system block, which covers the tools too, or the last tool
// when the request has no system blocks.
func markSystem(out *anthropicRequest, ttl string) {
	switch {
	case len(out.System) > 0:
		out.System[len(out.System)-1].CacheControl = makeCacheControl(ttl)
	case len(out.Tools) > 0:
		out.Tools[len(out.Tools)-1].CacheControl = makeCacheControl(ttl)
	}
}

// blockAtOrBefore returns the last block, in wire order, that came from input[index'] with
// index' <= index and that can carry a breakpoint; nil when there is none. Role system
// messages, folded text and blocks without an input origin are skipped.
func blockAtOrBefore(messages []anthropicMessage, index int) *anthropicBlock {
	for m := len(messages) - 1; m >= 0; m-- {
		if messages[m].Role == "system" {
			continue
		}
		for b := len(messages[m].Content) - 1; b >= 0; b-- {
			block := &messages[m].Content[b]
			if block.folded || !canCache(block) || block.inputRef == 0 || block.inputRef-1 > index {
				continue
			}
			return block
		}
	}
	return nil
}
