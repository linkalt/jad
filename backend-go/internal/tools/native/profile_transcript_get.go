package native

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"jad/backend-go/internal/tools"
)

// ptLocation is where a requested turn is: the source and the turn index in it.
type ptLocation struct {
	src, turn int
}

// locate finds the turn of an address: the newest source first, so a combined read takes a turn
// the default file holds again from the default file.
func (r *ptRun) locate(number int64) (ptLocation, bool) {
	for si := len(r.srcs) - 1; si >= 0; si-- {
		if index, found := r.srcs[si].find(number); found {
			return ptLocation{si, index}, true
		}
	}
	return ptLocation{}, false
}

// runGet returns the whole parts get_part names, in the order it named them, as one text paged by
// max_detail_bytes. A part that does not exist is named in missing; with none found it is an error.
func (t *profileTranscriptTool) runGet(ctx context.Context, _ tools.ExecutionContext, r *ptRun) tools.Result {
	wanted := map[ptLocation]map[int64]bool{}
	highest := map[ptLocation]int64{}
	var missing []string
	for _, address := range r.gets {
		location, found := r.locate(address.turn)
		if !found {
			missing = append(missing, address.String())
			continue
		}
		if wanted[location] == nil {
			wanted[location] = map[int64]bool{}
		}
		wanted[location][address.part] = true
		highest[location] = max(highest[location], address.part)
	}
	// A block keeps at most what a page at this offset can show; its whole length still counts.
	keep := int(min(r.offset, int64(1<<40))) + int(t.settings.MaxDetailBytes) + utf8.UTFMax
	blocks := map[ptAddr]ptBlockText{}
	denied := false
	for location, parts := range wanted {
		err := t.walkTurn(ctx, r.srcs[location.src], location.turn, r.hide, func(p *ptPart) bool {
			if parts[p.n] {
				if p.hidden {
					denied = true
				}
				blocks[p.addr()] = ptBlock(p, keep)
			}
			return p.n < highest[location]
		})
		if err != nil {
			return t.scanFailure(err)
		}
	}
	if denied {
		return t.fail(tools.StatusForbidden, "reasoning_denied", "Another profile's reasoning is not shown")
	}
	var stream []string
	total := 0
	for _, address := range r.gets {
		if block, found := blocks[address]; found {
			stream = append(stream, block.text)
			total += block.length
		} else if _, ok := r.locate(address.turn); ok {
			missing = append(missing, address.String())
		}
	}
	if len(stream) == 0 {
		return t.fail(tools.StatusNotFound, "no_such_part", "No such part", tools.Information{Key: "missing", Value: missing}, tools.Information{Key: "holds", Value: r.holds()})
	}
	total += 2 * (len(stream) - 1)
	text := strings.Join(stream, "\n\n")
	head := r.head()
	if len(missing) > 0 {
		head = append(head, tools.Information{Key: "missing", Value: missing})
	}
	r.cursor.Mode = ptModeGet
	reserve := ptHeadRender(slices.Concat(head, []tools.Information{
		{Key: "span", Value: fmt.Sprintf("%d-%d/%d", total, total, total)},
		{Key: "next", Value: map[string]any{"cursor": maxProfileTranscriptCursor(r.cursor)}},
		{Key: "cut", Value: true},
	}))
	size := int(min(t.settings.MaxDetailBytes, max(t.settings.ResponseMaxBytes-int64(reserve), 1)))
	if r.offset > int64(total) {
		return t.fail(tools.StatusError, "cursor_stale", "The transcript changed since this cursor was made; repeat the call without cursor")
	}
	page, next := ptTextPage(text, int(r.offset), size)
	if end := int(r.offset) + len(page); next < 0 && end < total {
		next = end
	}
	if total > size || r.offset > 0 {
		head = append(head, tools.Information{Key: "span", Value: fmt.Sprintf("%d-%d/%d", r.offset, r.offset+int64(len(page)), total)})
	}
	if next >= 0 {
		cursor := r.cursor
		cursor.Offset = int64(next)
		head = append(head, tools.Information{Key: "next", Value: map[string]any{"cursor": encodeProfileTranscriptCursor(cursor)}})
	}
	return t.finish(head, page)
}

// ptBlockText is one part as get_part shows it: text holds the first bytes of it (all of it when
// it is shorter than keep) and length its whole size.
type ptBlockText struct {
	text   string
	length int
}

// ptBlock writes a part as a header line with its address, kind and names, then its whole text.
func ptBlock(p *ptPart, keep int) ptBlockText {
	header := "== " + p.addr().String() + " " + p.kind
	switch p.kind {
	case ptToolCall:
		header += " " + p.name
		if p.callID != "" {
			header += " " + p.callID
		}
	case ptToolResult:
		if p.name != "" {
			header += " " + p.name
		}
		header += " (" + p.status + ")"
		if p.callID != "" {
			header += " " + p.callID
		}
	}
	text := header + "\n" + p.full()
	if len(text) > keep {
		return ptBlockText{text: text[:keep], length: len(text)}
	}
	return ptBlockText{text: text, length: len(text)}
}

// ptTextPage cuts text at offset to at most size bytes on rune boundaries (at least one rune, so a
// page always moves on) and returns the offset the next page starts at, -1 for the last page.
func ptTextPage(text string, offset, size int) (string, int) {
	for offset < len(text) && !utf8.RuneStart(text[offset]) {
		offset++
	}
	end := min(offset+size, len(text))
	for end < len(text) && end > offset && !utf8.RuneStart(text[end]) {
		end--
	}
	if end == offset && offset < len(text) {
		_, width := utf8.DecodeRuneInString(text[offset:])
		end = offset + width
	}
	if end >= len(text) {
		return text[offset:], -1
	}
	return text[offset:end], end
}
