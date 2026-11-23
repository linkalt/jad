package native

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"jad/backend-go/internal/tools"
)

// codeContextResult is what one read or update item did to the task.
type codeContextResult struct {
	// failure is a typed item error; the item changed nothing.
	failure   *codeContextItemError
	v2Summary string
	// entry is the entry as the item left it; kept is false when nothing was saved.
	entry codeContextEntry
	kept  bool
	// code is the bytes read, printed when print is set.
	code []byte
	path string
	// data is the whole file the item read, at path, so the task's other entries of
	// that file are checked without reading it again.
	data    []byte
	print   bool
	changed bool
}

// errCodeContextAllFailed ends a mutation whose every item failed, so nothing is written.
var errCodeContextAllFailed = errors.New("every item failed")

// codeContextWrite answers read and update, of one range or of items. The items are
// applied in order to the task in one write; one that fails is reported on its line and
// does not stop the others. When every item fails nothing is written and the answer is a
// tool error.
func codeContextWrite(call codeContextCall, reader codeContextReader, store codeContextStore, by string) tools.Result {
	callID := reader.execution.CallID
	items := call.items
	if !call.has["items"] && call.has["id"] {
		// update of one entry named by ids: no item says more, so its hashes are refreshed.
		items = []codeContextCall{call}
	}
	// One item is answered as one range is: its own result, or its own error. More are a batch.
	batch := len(items) > 1
	// An item that cannot be done fails alone: a field of the wrong type (item.err), a description
	// or priority out of bounds, or a field the action needs and the item lacks.
	results := make([]codeContextResult, len(items))
	failed := 0
	for index, item := range items {
		failure := item.err
		if failure == nil {
			failure = validateCodeContextItem(item, reader.settings)
		}
		if missing := codeContextMissingFields(item); failure == nil && missing != "" {
			failure = &codeContextItemError{status: tools.StatusInvalidInput, code: "missing_fields", summary: missing}
		}
		if results[index].failure = failure; failure != nil {
			failed++
		}
	}
	if len(items) > 0 && failed == len(items) {
		// Nothing to apply: the task is not even loaded.
		return codeContextAllFailed(callID, batch, results)
	}
	done := 0
	document, err := store.mutate(call.task, by, reader.settings.MaxStorageBytes, func(document *codeContextDocument) error {
		changed := false
		if call.has["task_description"] && document.Description != call.taskDescription {
			document.Description, changed = call.taskDescription, true
		}
		for index, item := range items {
			if results[index].failure != nil {
				continue
			}
			if item.action == "update" {
				results[index] = applyCodeContextUpdate(document, item, reader, by)
			} else {
				results[index] = applyCodeContextRead(document, item, reader, by)
			}
			if results[index].failure == nil {
				done++
				changed = changed || results[index].changed
			}
		}
		switch {
		case len(items) > 0 && done == 0:
			return errCodeContextAllFailed
		case !changed:
			return errCodeContextNoChange
		}
		return nil
	})
	switch {
	case errors.Is(err, errCodeContextAllFailed):
		return codeContextAllFailed(callID, batch, results)
	case errors.Is(err, errCodeContextNoChange):
		document, err = store.load(call.task)
	}
	if err != nil {
		return codeContextStoreFailure(callID, err)
	}

	stale := codeContextStaleInFilesRead(document, results, reader)

	var v2Out strings.Builder
	switch {
	case !batch && len(items) == 0:
		// task_description-only update emits empty body in v2
	case !batch && len(items) == 1:
		if results[0].print {
			v2Out.WriteString(results[0].v2Summary)
		} else {
			fmt.Fprintf(&v2Out, "saved: #%d", results[0].entry.ID)
		}
		if len(stale) > 0 {
			v2Out.WriteString("; stale " + codeContextIDSpans(stale))
		}
		v2Out.WriteByte('\n')
		writeCodeContextResult(&v2Out, results[0], reader.settings.MaxOutputBytes)
	default:
		if len(stale) > 0 {
			v2Out.WriteString("stale " + codeContextIDSpans(stale) + "\n")
		}
		// The saved line has one token per input item, in input order: "#<id>" for a saved
		// item, "failed" for a failed one (its detail follows below) and "unsaved" for a
		// printed read that max_entries kept out of the task. It is left out when no item
		// was saved, so a batch that only prints or only fails has no saved line.
		hasSaved := false
		for _, result := range results {
			if result.failure == nil && !result.print {
				hasSaved = true
				break
			}
		}
		if hasSaved {
			saved := make([]string, len(results))
			for index, result := range results {
				switch {
				case result.failure != nil:
					saved[index] = "failed"
				case result.entry.ID > 0:
					saved[index] = fmt.Sprintf("#%d", result.entry.ID)
				default:
					saved[index] = "unsaved"
				}
			}
			v2Out.WriteString("saved: " + strings.Join(saved, " ") + "\n")
		}
		v2Budget := reader.settings.MaxOutputBytes
		for index, result := range results {
			if result.failure != nil {
				fmt.Fprintf(&v2Out, "item %d failed (%s): %s\n", index+1, result.failure.code, oneLine(result.failure.summary))
				continue
			}
			if !result.print {
				continue
			}
			fmt.Fprintf(&v2Out, "item %d: %s\n", index+1, result.v2Summary)
			v2Budget -= writeCodeContextResult(&v2Out, result, v2Budget)
		}
	}

	return codeContextOKResult([]tools.Information{{Key: "gen", Value: document.Generation}}, v2Out.String())
}

// codeContextStaleInFilesRead checks the task's entries of the files the call's items
// read against the bytes already read, and answers the stale ones' ids, smallest first.
// No file is read again and no other file is checked; a relocation is not stale, and
// get and list save it.
func codeContextStaleInFilesRead(document codeContextDocument, results []codeContextResult, reader codeContextReader) []int64 {
	checker := newCodeContextChecker(reader)
	for _, result := range results {
		if result.failure == nil && result.path != "" {
			if _, read := checker.files[result.path]; !read {
				checker.files[result.path] = &codeContextFile{data: result.data, sha256: codeContextSHA256(result.data)}
			}
		}
	}
	var entries []codeContextEntry
	for _, entry := range document.Entries {
		if _, read := checker.files[entry.Path]; read {
			entries = append(entries, entry)
		}
	}
	statuses := checker.checkAll(entries)
	settleCodeContextRelocations(document, statuses)
	var stale []int64
	for _, entry := range entries {
		if statuses[entry.ID].stale {
			stale = append(stale, entry.ID)
		}
	}
	slices.Sort(stale)
	return stale
}

// writeCodeContextResult writes a printing read's entry and its code while it fits
// budget bytes. It answers the code bytes printed. A write that only saves has nothing
// to print: its answer is the word saved.
func writeCodeContextResult(output *strings.Builder, result codeContextResult, budget int64) int64 {
	if !result.print {
		return 0
	}
	start, end := result.entry.Start, result.entry.End
	fmt.Fprintf(output, "=== %s lines %d-%d ===\n", result.path, start, end)
	if result.kept {
		where := fmt.Sprintf("lines %d-%d", start, end)
		writeCodeContextEntry(output, result.entry, where, "")
	}
	printed := int64(len(result.code))
	if printed > budget {
		hint := fmt.Sprintf("get it with ids [%d]", result.entry.ID)
		if !result.kept {
			hint = "read it again in another call"
		}
		fmt.Fprintf(output, "(code not printed: this call reached max_output_bytes; %s)\n", hint)
		return 0
	}
	writeCodeContextCode(output, result.code, codeContextToken())
	return printed
}

// codeContextAllFailed is the tool error of a call none of whose items was done.
func codeContextAllFailed(callID string, batch bool, results []codeContextResult) tools.Result {
	if !batch {
		return results[0].failure.toResult(callID)
	}
	information := make([]tools.Information, 0, len(results))
	var v2Body strings.Builder
	for index, result := range results {
		failure := result.failure
		summary := oneLine(failure.summary)
		information = append(information, tools.Information{Key: fmt.Sprintf("item_%d", index+1), Value: failure.code + ": " + summary})
		fmt.Fprintf(&v2Body, "item %d (%s): %s\n", index+1, failure.code, summary)
	}
	first := results[0].failure
	res := tools.ExecutionErrorResult(callID, first.status, "all_items_failed", fmt.Sprintf("none of the %d items was done; item 1: %s", len(results), oneLine(first.summary)), information...)
	res.Body = v2Body.String()
	return res
}

// applyCodeContextRead saves lines start..end. Without a description it prints them:
// lines an entry already holds unchanged are not saved again, and the exact range of a
// stale entry refreshes that entry. With a description the caller has seen the code, so
// it is saved, or the entry of the same range described, without printing it.
func applyCodeContextRead(document *codeContextDocument, call codeContextCall, reader codeContextReader, by string) codeContextResult {
	read, failure := reader.readRange(call.path, call.start, call.end)
	if failure != nil {
		return codeContextResult{failure: failure}
	}
	result := codeContextResult{code: read.content, path: read.path, data: read.data, print: !call.has["description"], kept: true}
	holds := func(entry codeContextEntry) bool {
		content, _, ok := codeContextLines(read.data, entry.Start, entry.End)
		return ok && codeContextSHA256(content) == entry.ContentSHA256
	}
	exact := slices.IndexFunc(document.Entries, func(entry codeContextEntry) bool {
		return entry.Path == read.path && entry.Start == call.start && entry.End == call.end
	})
	if exact >= 0 {
		entry := document.Entries[exact]
		if holds(entry) && !call.has["description"] && !call.has["priority"] {
			result.entry = entry
			result.v2Summary = fmt.Sprintf("already #%d", entry.ID)
			return result
		}
		result.v2Summary = fmt.Sprintf("updated #%d", entry.ID)
		if !holds(entry) && result.print {
			result.v2Summary = fmt.Sprintf("updated #%d (code changed; check description)", entry.ID)
		}
		read.store(&entry)
		setCodeContextFields(&entry, call)
		entry.UpdatedBy, entry.UpdatedAt, entry.Generation = by, codeContextTimestamp(), document.Generation
		document.Entries[exact] = entry
		result.entry, result.changed = entry, true
		return result
	}
	if result.print {
		for _, entry := range document.Entries {
			if entry.Path == read.path && entry.Start <= call.start && entry.End >= call.end && holds(entry) {
				result.entry = entry
				result.entry.Start, result.entry.End = call.start, call.end
				result.kept = false
				result.v2Summary = fmt.Sprintf("inside #%d (%d-%d)", entry.ID, entry.Start, entry.End)
				return result
			}
		}
	}
	if int64(len(document.Entries)) >= reader.settings.MaxEntries {
		summary := fmt.Sprintf("the task already has %d entries; max_entries is %d", len(document.Entries), reader.settings.MaxEntries)
		if !result.print {
			return codeContextResult{failure: &codeContextItemError{status: tools.StatusInvalidInput, code: "too_many_entries", summary: summary}}
		}
		result.entry = codeContextEntry{Start: call.start, End: call.end}
		result.kept, result.v2Summary = false, "not saved: "+summary
		return result
	}
	entry := codeContextEntry{
		ID: document.NextID, Priority: reader.settings.DefaultPriority, Path: read.path, Start: call.start, End: call.end,
		UpdatedBy: by, UpdatedAt: codeContextTimestamp(), Generation: document.Generation,
	}
	read.store(&entry)
	setCodeContextFields(&entry, call)
	document.NextID++
	document.Entries = append(document.Entries, entry)
	result.entry, result.changed = entry, true
	result.v2Summary = fmt.Sprintf("saved #%d", entry.ID)
	if entry.Description == "" {
		result.v2Summary += " (no description)"
	}
	return result
}

// applyCodeContextUpdate changes entry id: its range, read again, its description and
// its priority. The id is kept.
func applyCodeContextUpdate(document *codeContextDocument, call codeContextCall, reader codeContextReader, by string) codeContextResult {
	index := slices.IndexFunc(document.Entries, func(entry codeContextEntry) bool { return entry.ID == call.id })
	if index < 0 {
		return codeContextResult{failure: &codeContextItemError{status: tools.StatusNotFound, code: "entry_not_found", summary: fmt.Sprintf("task %s has no entry %d", call.task, call.id)}}
	}
	entry := document.Entries[index]
	path, start, end := entry.Path, entry.Start, entry.End
	if call.has["path"] {
		path = call.path
	}
	if call.has["start"] {
		start = call.start
	}
	if call.has["end"] {
		end = call.end
	}
	read, failure := reader.readRange(path, start, end)
	if failure != nil {
		return codeContextResult{failure: failure}
	}
	for _, other := range document.Entries {
		if other.ID != entry.ID && other.Path == read.path && other.Start == start && other.End == end {
			return codeContextResult{failure: &codeContextItemError{status: tools.StatusInvalidInput, code: "duplicate_entry", summary: fmt.Sprintf("entry %d already reads this range; drop one of them", other.ID)}}
		}
	}
	entry.Path, entry.Start, entry.End = read.path, start, end
	read.store(&entry)
	setCodeContextFields(&entry, call)
	entry.UpdatedBy, entry.UpdatedAt, entry.Generation = by, codeContextTimestamp(), document.Generation
	document.Entries[index] = entry
	return codeContextResult{entry: entry, path: read.path, data: read.data, kept: true, changed: true, v2Summary: fmt.Sprintf("updated #%d", entry.ID)}
}

// setCodeContextFields sets the description and priority the call gives.
func setCodeContextFields(entry *codeContextEntry, call codeContextCall) {
	if call.has["description"] {
		entry.Description = call.description
	}
	if call.has["priority"] {
		entry.Priority = call.priority
	}
}
