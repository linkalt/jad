package native

import (
	"bytes"
	"fmt"
	"slices"
	"sort"
	"strings"

	"jad/backend-go/internal/tools"
)

// selectCodeContextEntries picks the entries the call's ids and id ranges name (all
// without), by priority, and the ids and ranges that name no entry.
func selectCodeContextEntries(document codeContextDocument, call codeContextCall) ([]codeContextEntry, []string) {
	if !call.has["ids"] {
		return sortedCodeContextEntries(document.Entries), nil
	}
	var selected []codeContextEntry
	var found []int64
	for _, entry := range document.Entries {
		if call.selects(entry.ID) {
			selected = append(selected, entry)
			found = append(found, entry.ID)
		}
	}
	return sortedCodeContextEntries(selected), call.unmatched(found)
}

func sortedCodeContextEntries(entries []codeContextEntry) []codeContextEntry {
	sorted := append([]codeContextEntry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Priority != sorted[j].Priority {
			return sorted[i].Priority < sorted[j].Priority
		}
		return sorted[i].ID < sorted[j].ID
	})
	return sorted
}

// codeContextChecked is the selected entries of a call checked against their files, with
// the ranges of relocated entries already moved.
type codeContextChecked struct {
	document  codeContextDocument
	entries   []codeContextEntry
	statuses  map[int64]codeContextStatus
	relocated int
	// staleIDs are the stale entries' ids, smallest first.
	staleIDs []int64
	note     string
}

// checkCodeContextTask checks the entries, keeps the relocations no other entry
// contradicts and saves them.
func checkCodeContextTask(task string, reader codeContextReader, store codeContextStore, by string, document codeContextDocument, selected []codeContextEntry) codeContextChecked {
	statuses := newCodeContextChecker(reader).checkAll(selected)
	settleCodeContextRelocations(document, statuses)
	document, _, note := saveCodeContextRelocations(store, task, by, reader.settings.MaxStorageBytes, document, statuses)
	checked := codeContextChecked{document: document, statuses: statuses, note: note, entries: make([]codeContextEntry, len(selected))}
	for index, entry := range selected {
		status := statuses[entry.ID]
		if status.relocated {
			entry.Start, entry.End = status.start, status.end
			checked.relocated++
		}
		if status.stale {
			checked.staleIDs = append(checked.staleIDs, entry.ID)
		}
		checked.entries[index] = entry
	}
	slices.Sort(checked.staleIDs)
	return checked
}

// counts is ", N relocated, M stale (#ids)" for what the check found, so the header
// names the entries to re-read without a list.
func (c codeContextChecked) counts() string {
	text := ""
	if c.relocated > 0 {
		text += fmt.Sprintf(", %d relocated", c.relocated)
	}
	if len(c.staleIDs) > 0 {
		text += fmt.Sprintf(", %d stale (%s)", len(c.staleIDs), codeContextIDSpans(c.staleIDs))
	}
	return text
}

// codeContextIDSpans names sorted ids as "#3, #7-9": a run of consecutive ids is one
// span, as ids takes ranges.
func codeContextIDSpans(ids []int64) string {
	var parts []string
	for index := 0; index < len(ids); {
		last := index
		for last+1 < len(ids) && ids[last+1] == ids[last]+1 {
			last++
		}
		if last == index {
			parts = append(parts, fmt.Sprintf("#%d", ids[index]))
		} else {
			parts = append(parts, fmt.Sprintf("#%d-%d", ids[index], ids[last]))
		}
		index = last + 1
	}
	return strings.Join(parts, ", ")
}

// codeContextList answers list with a task: one line per entry, by priority, checked
// against its file, and its description.
func codeContextList(call codeContextCall, reader codeContextReader, store codeContextStore, by string) tools.Result {
	document, err := store.load(call.task)
	if err != nil {
		return codeContextStoreFailure(reader.execution.CallID, err)
	}
	selected, _ := selectCodeContextEntries(document, codeContextCall{})
	checked := checkCodeContextTask(call.task, reader, store, by, document, selected)
	var output strings.Builder
	fmt.Fprintf(&output, "code_context task %s, generation %d: ", call.task, checked.document.Generation)
	if len(selected) == 0 {
		output.WriteString("no entries; save ranges with read")
	} else {
		fmt.Fprintf(&output, "%d entries%s", len(selected), checked.counts())
	}
	output.WriteString(codeContextTaskDescriptionLine(checked.document) + "\n")
	if checked.note != "" {
		output.WriteString(checked.note + "\n")
	}
	var entryBuf strings.Builder
	budget := reader.settings.MaxListBytes
	withheld := 0
	overflowed := false
	for _, entry := range checked.entries {
		where := codeContextWhere(entry)
		note := codeContextNote(checked.statuses[entry.ID])
		if !overflowed {
			entryBuf.Reset()
			writeCodeContextEntry(&entryBuf, entry, where, note)
			if int64(output.Len()+entryBuf.Len()) <= budget {
				output.WriteString(entryBuf.String())
				continue
			}
			overflowed = true
		}
		writeCodeContextEntryHeader(&output, entry, where, note)
		if entry.Description != "" {
			withheld++
		}
	}
	if withheld > 0 {
		fmt.Fprintf(&output, "(descriptions of %d entries left out: max_list_bytes is %d; find searches them, get with ids prints them)\n", withheld, budget)
	}

	var v2Out strings.Builder
	if checked.document.Description != "" {
		v2Out.WriteString("task description: " + strings.ReplaceAll(checked.document.Description, "\n", "\n  ") + "\n")
	}
	if checked.note != "" {
		v2Out.WriteString(checked.note + "\n")
	}
	var v2EntryBuf strings.Builder
	v2Withheld := 0
	v2Overflowed := false
	for _, entry := range checked.entries {
		where := codeContextWhere(entry)
		note := codeContextNote(checked.statuses[entry.ID])
		if !v2Overflowed {
			v2EntryBuf.Reset()
			writeCodeContextEntry(&v2EntryBuf, entry, where, note)
			if int64(v2Out.Len()+v2EntryBuf.Len()) <= budget {
				v2Out.WriteString(v2EntryBuf.String())
				continue
			}
			v2Overflowed = true
		}
		writeCodeContextEntryHeader(&v2Out, entry, where, note)
		if entry.Description != "" {
			v2Withheld++
		}
	}
	if v2Withheld > 0 {
		fmt.Fprintf(&v2Out, "(%d descriptions omitted; max_list_bytes=%d)\n", v2Withheld, budget)
	}

	return codeContextOKResult(
		reader.execution.ResultFormat,
		output.String(),
		[]tools.Information{{Key: "gen", Value: checked.document.Generation}},
		v2Out.String(),
	)
}

func writeCodeContextEntryHeader(output *strings.Builder, entry codeContextEntry, where, note string) {
	writeCodeContextEntryPrefix(output, entry, where, note)
	output.WriteByte('\n')
}

func writeCodeContextEntryPrefix(output *strings.Builder, entry codeContextEntry, where, note string) {
	fmt.Fprintf(output, "#%d p%d %s", entry.ID, entry.Priority, where)
	if note != "" {
		output.WriteString(" [" + note + "]")
	}
}

// writeCodeContextEntry writes one entry: "#id p<priority> where [note]", then its
// description, the first line on the same line and the rest indented below.
func writeCodeContextEntry(output *strings.Builder, entry codeContextEntry, where, note string) {
	writeCodeContextEntryPrefix(output, entry, where, note)
	if entry.Description == "" {
		output.WriteString("  (no description)\n")
		return
	}
	first, rest, _ := strings.Cut(entry.Description, "\n")
	output.WriteString("  " + first + "\n")
	if rest != "" {
		output.WriteString(indentCodeContext(rest, "  ") + "\n")
	}
}

// codeContextWhere is an entry's range as path:start-end.
func codeContextWhere(entry codeContextEntry) string {
	return fmt.Sprintf("%s:%d-%d", entry.Path, entry.Start, entry.End)
}

// codeContextNote says what a check found of an entry: stale and why, or where it moved
// from; nothing for an entry that is where it was.
func codeContextNote(status codeContextStatus) string {
	switch {
	case status.stale:
		return "stale: " + status.reason
	case status.relocated:
		return fmt.Sprintf("moved from %d-%d", status.fromStart, status.fromEnd)
	}
	return ""
}

// codeContextBlock is the code printed once for one or more current entries of one file
// whose ranges overlap or touch.
type codeContextBlock struct {
	path       string
	start, end int64
	priority   int64
	entries    []codeContextEntry
	content    []byte
}

func codeContextGet(call codeContextCall, reader codeContextReader, store codeContextStore, by string) tools.Result {
	document, err := store.load(call.task)
	if err != nil {
		return codeContextStoreFailure(reader.execution.CallID, err)
	}
	selected, missing := selectCodeContextEntries(document, call)
	checked := checkCodeContextTask(call.task, reader, store, by, document, selected)
	document, statuses := checked.document, checked.statuses
	var stale []codeContextEntry
	byPath := map[string][]codeContextEntry{}
	for _, entry := range checked.entries {
		if statuses[entry.ID].stale {
			stale = append(stale, entry)
			continue
		}
		byPath[entry.Path] = append(byPath[entry.Path], entry)
	}
	var notes []string
	if checked.note != "" {
		notes = append(notes, checked.note)
	}
	if len(missing) > 0 {
		notes = append(notes, "no entry "+strings.Join(missing, ", "))
	}
	if len(document.Entries) == 0 {
		notes = append(notes, "the task has no entries; save ranges with read")
	}

	token := codeContextToken()
	var shown []string
	var left []codeContextBlock
	var used int64
	cutoff := int64(0)
	shownEntries, leftEntries := 0, 0
	for _, block := range mergeCodeContextBlocks(byPath, statuses) {
		rendered := renderCodeContextBlock(block, statuses, token)
		if cutoff == 0 || block.priority <= cutoff {
			if used+int64(len(rendered)) <= reader.settings.MaxOutputBytes {
				shown = append(shown, rendered)
				shownEntries += len(block.entries)
				used += int64(len(rendered))
				continue
			}
			if cutoff == 0 {
				cutoff = block.priority
			}
		}
		left = append(left, block)
		leftEntries += len(block.entries)
	}

	var output strings.Builder
	fmt.Fprintf(&output, "code_context task %s, generation %d: %d entries shown%s", call.task, document.Generation, shownEntries, checked.counts())
	if leftEntries > 0 {
		fmt.Fprintf(&output, ", %d left out by max_output_bytes", leftEntries)
	}
	output.WriteString(codeContextTaskDescriptionLine(document) + "\n")
	for _, note := range notes {
		output.WriteString(note + "\n")
	}
	for _, rendered := range shown {
		output.WriteString("\n" + rendered)
	}
	if len(stale) > 0 {
		fmt.Fprintf(&output, "\n=== %d stale entries: their code is not shown. Re-read each range (read of the same range refreshes its entry), then update or drop it ===\n", len(stale))
		for _, entry := range stale {
			writeCodeContextEntry(&output, entry, codeContextWhere(entry), codeContextNote(statuses[entry.ID]))
		}
	}
	if leftEntries > 0 {
		output.WriteString("\n=== left out by max_output_bytes: get them with ids ===\n")
		for _, block := range left {
			for _, entry := range block.entries {
				fmt.Fprintf(&output, "#%d p%d %s\n", entry.ID, entry.Priority, codeContextWhere(entry))
			}
		}
	}

	var v2Out strings.Builder
	if document.Description != "" {
		v2Out.WriteString("task description: " + strings.ReplaceAll(document.Description, "\n", "\n  ") + "\n")
	}
	if checked.note != "" {
		v2Out.WriteString(checked.note + "\n")
	}
	if len(missing) > 0 {
		v2Out.WriteString("no entry " + strings.Join(missing, ", ") + "\n")
	}
	for _, rendered := range shown {
		if v2Out.Len() > 0 {
			v2Out.WriteByte('\n')
		}
		v2Out.WriteString(rendered)
	}
	if len(stale) > 0 {
		if v2Out.Len() > 0 {
			v2Out.WriteByte('\n')
		}
		v2Out.WriteString("=== stale (code not shown) ===\n")
		for _, entry := range stale {
			writeCodeContextEntry(&v2Out, entry, codeContextWhere(entry), codeContextNote(statuses[entry.ID]))
		}
	}
	if leftEntries > 0 {
		if v2Out.Len() > 0 {
			v2Out.WriteByte('\n')
		}
		v2Out.WriteString("=== left out (max_output_bytes) ===\n")
		for _, block := range left {
			for _, entry := range block.entries {
				fmt.Fprintf(&v2Out, "#%d p%d %s\n", entry.ID, entry.Priority, codeContextWhere(entry))
			}
		}
	}
	return codeContextOKResult(
		reader.execution.ResultFormat,
		output.String(),
		[]tools.Information{{Key: "gen", Value: document.Generation}},
		v2Out.String(),
	)
}

// mergeCodeContextBlocks joins the current entries of each file whose ranges overlap or
// touch into one block, ordered by the block's best priority, then path and line.
func mergeCodeContextBlocks(byPath map[string][]codeContextEntry, statuses map[int64]codeContextStatus) []codeContextBlock {
	var blocks []codeContextBlock
	for path, entries := range byPath {
		sort.SliceStable(entries, func(i, j int) bool {
			if entries[i].Start != entries[j].Start {
				return entries[i].Start < entries[j].Start
			}
			return entries[i].End < entries[j].End
		})
		var group []codeContextBlock
		for _, entry := range entries {
			if last := len(group) - 1; last >= 0 && entry.Start <= group[last].end+1 {
				block := &group[last]
				block.entries = append(block.entries, entry)
				block.end = max(block.end, entry.End)
				block.priority = min(block.priority, entry.Priority)
				continue
			}
			group = append(group, codeContextBlock{path: path, start: entry.Start, end: entry.End, priority: entry.Priority, entries: []codeContextEntry{entry}})
		}
		for index := range group {
			block := &group[index]
			if len(block.entries) == 1 {
				block.content = statuses[block.entries[0].ID].content
				continue
			}
			block.content = joinCodeContextContent(*block, statuses)
		}
		blocks = append(blocks, group...)
	}
	sort.SliceStable(blocks, func(i, j int) bool {
		if blocks[i].priority != blocks[j].priority {
			return blocks[i].priority < blocks[j].priority
		}
		if blocks[i].path != blocks[j].path {
			return blocks[i].path < blocks[j].path
		}
		return blocks[i].start < blocks[j].start
	})
	return blocks
}

// joinCodeContextContent builds a merged block's lines from its entries' checked bytes,
// so every printed line is one some entry verified. Entries are sorted by start.
func joinCodeContextContent(block codeContextBlock, statuses map[int64]codeContextStatus) []byte {
	var content []byte
	next := block.start
	for _, entry := range block.entries {
		if entry.End < next {
			continue
		}
		lines := splitCodeContextLines(statuses[entry.ID].content)
		skip := next - entry.Start
		for _, line := range lines[skip:] {
			content = append(content, line...)
		}
		next = entry.End + 1
	}
	return content
}

// splitCodeContextLines splits bytes after each newline, keeping the newlines.
func splitCodeContextLines(content []byte) [][]byte {
	var lines [][]byte
	for len(content) > 0 {
		index := bytes.IndexByte(content, '\n')
		if index < 0 {
			lines = append(lines, content)
			break
		}
		lines = append(lines, content[:index+1])
		content = content[index+1:]
	}
	return lines
}

func renderCodeContextBlock(block codeContextBlock, statuses map[int64]codeContextStatus, token string) string {
	var output strings.Builder
	fmt.Fprintf(&output, "=== %s lines %d-%d ===\n", block.path, block.start, block.end)
	for _, entry := range block.entries {
		writeCodeContextEntry(&output, entry, fmt.Sprintf("lines %d-%d", entry.Start, entry.End), codeContextNote(statuses[entry.ID]))
	}
	writeCodeContextCode(&output, block.content, token)
	return output.String()
}

// writeCodeContextCode writes code between the call's markers.
func writeCodeContextCode(output *strings.Builder, content []byte, token string) {
	fmt.Fprintf(output, "--- code %s ---\n", token)
	output.Write(content)
	if len(content) > 0 && content[len(content)-1] != '\n' {
		output.WriteString("\n")
	}
	fmt.Fprintf(output, "--- end code %s ---\n", token)
}
