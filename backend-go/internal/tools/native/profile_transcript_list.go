package native

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"jad/backend-go/internal/tools"
)

// ptNotice opens a page whose older parts were left out.
const ptNotice = "[truncated at head: older parts omitted; use cursor]"

// ptLine is one listed part: its address, the file it is in (index into the call's sources) and
// its line.
type ptLine struct {
	addr ptAddr
	src  int
	text string
}

// ptHeadRender is the size of a head line, so a page keeps room for it.
func ptHeadRender(head []tools.Information) int {
	text, err := tools.Render(tools.Result{Head: head})
	if err != nil {
		return 0
	}
	return len(text)
}

// head collects the head keys every success carries; the caller adds next, cut and the others.
func (r *ptRun) head() []tools.Information {
	var head []tools.Information
	if r.canonical != "" {
		head = append(head, tools.Information{Key: "profile", Value: r.canonical})
	}
	if r.subagent != "" {
		head = append(head, tools.Information{Key: "subagent", Value: r.subagent})
	}
	return head
}

// holds is the range of turns the call's files hold, for orientation.
func (r *ptRun) holds() string {
	first, last, found := int64(0), int64(0), false
	for _, src := range r.srcs {
		if src.visible == 0 {
			continue
		}
		if !found {
			first, found = src.turns[0].number, true
		}
		last = src.turns[src.visible-1].number
	}
	if !found {
		return ""
	}
	return fmt.Sprintf("%d-%d", first, last)
}

// runList lists the newest parts that pass the filter, or the ones before a cursor's position,
// oldest first within the page. It reads turns from the newest back and stops once the page and
// one part more are decided, so the cost follows the page, not the file (a search can read it all).
func (t *profileTranscriptTool) runList(ctx context.Context, _ tools.ExecutionContext, r *ptRun) tools.Result {
	head := append(r.head(), tools.Information{Key: "holds", Value: r.holds()})
	reserve := ptHeadRender(slices.Concat(head, []tools.Information{
		{Key: "next", Value: map[string]any{"cursor": maxProfileTranscriptCursor(r.cursor)}},
		{Key: "cut", Value: true},
	}))
	budget := int(t.settings.ResponseMaxBytes) - reserve - len(ptNotice) - 1
	if r.combined && len(r.srcs) == 2 {
		budget -= 2 * (len(ptSourceMarker(ptNameBackup)) + 1)
	}
	budget = max(budget, 0)
	need := int(t.settings.MaxListEntries) + 1
	lines, err := t.collectParts(ctx, r, need, budget)
	if err != nil {
		return t.scanFailure(err)
	}
	if len(lines) == 0 {
		return t.fail(tools.StatusNotFound, "no_matching_parts", "No part matches", tools.Information{Key: "holds", Value: r.holds()})
	}
	count, used := 0, 0
	for index, line := range lines {
		if index > 0 && (index >= int(t.settings.MaxListEntries) || used+len(line.text)+1 > budget) {
			break
		}
		used += len(line.text) + 1
		count++
	}
	page := lines[:count]
	more := count < len(lines)
	var body strings.Builder
	if more {
		body.WriteString(ptNotice)
		body.WriteByte('\n')
	}
	marks := r.combined && ptSourcesIn(page) > 1
	previous := -1
	for index := len(page) - 1; index >= 0; index-- {
		line := page[index]
		if marks && line.src != previous {
			body.WriteString(ptSourceMarker(r.srcs[line.src].name))
			body.WriteByte('\n')
			previous = line.src
		}
		body.WriteString(line.text)
		if index > 0 {
			body.WriteByte('\n')
		}
	}
	if more {
		oldest := page[len(page)-1].addr
		next := r.cursor
		next.BeforeTurn, next.BeforePart = oldest.turn, oldest.part
		head = append(head, tools.Information{Key: "next", Value: map[string]any{"cursor": encodeProfileTranscriptCursor(next)}})
	}
	return t.finish(head, body.String())
}

func ptSourceMarker(name string) string { return "--- source: " + name + " ---" }

// ptSourcesIn counts the files a page's lines come from.
func ptSourcesIn(lines []ptLine) int {
	seen := map[int]bool{}
	for _, line := range lines {
		seen[line.src] = true
	}
	return len(seen)
}

// collectParts walks the turns newest first, across the sources newest first, and returns the
// selected parts newest first until it holds need lines or more bytes than budget. In a turn it
// keeps only the last parts that can still be needed.
func (t *profileTranscriptTool) collectParts(ctx context.Context, r *ptRun, need, budget int) ([]ptLine, error) {
	var lines []ptLine
	used := 0
	for si := len(r.srcs) - 1; si >= 0; si-- {
		src := r.srcs[si]
		for ti := src.visible - 1; ti >= 0; ti-- {
			number := src.turns[ti].number
			if r.hasBound && number > r.bound.turn || !r.filter.turnMayMatch(number) {
				continue
			}
			ring := ptRing{limit: need - len(lines)}
			err := t.walkTurn(ctx, src, ti, r.hide, func(p *ptPart) bool {
				if r.hasBound && number == r.bound.turn && p.n >= r.bound.part {
					return false
				}
				if r.filter.match(p) {
					ring.add(*p)
				}
				return true
			})
			if err != nil {
				return nil, err
			}
			parts := ring.items()
			for index := len(parts) - 1; index >= 0; index-- {
				text := t.partLine(&parts[index], r.filter.search)
				lines = append(lines, ptLine{addr: parts[index].addr(), src: si, text: text})
				used += len(text) + 1
			}
			if len(lines) >= need || used > budget && len(lines) >= 2 {
				return lines, nil
			}
		}
	}
	return lines, nil
}

// finish builds the success: head and body, with the body cut in the middle when even the first
// line made it larger than response_max_bytes.
func (t *profileTranscriptTool) finish(head []tools.Information, body string) tools.Result {
	limit := int(t.settings.ResponseMaxBytes)
	headLen := ptHeadRender(head)
	if body != "" && headLen+len(body) > limit {
		withCut := append(append([]tools.Information(nil), head...), tools.Information{Key: "cut", Value: true})
		if shortened := midCut(body, max(limit-ptHeadRender(withCut), 0)); shortened != body {
			body, head = shortened, withCut
		}
	}
	return tools.Result{Head: head, Body: body, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}
}
