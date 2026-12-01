package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/tools"
)

const (
	asyncToolID = "native.async"

	asyncActionWait   = "wait"
	asyncActionList   = "list"
	asyncActionStatus = "status"
	asyncActionStop   = "stop"

	asyncStopReason       = "stopped_by_agent"
	asyncLostStopMsg      = "The work belongs to a previous backend instance and cannot be safely signaled"
	asyncForeignStopMsg   = "The work runs in another backend server that shares this tool storage; only that server can stop it"
	asyncMaxMessagesBytes = 8192
)

var asyncInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "action":{"type":"string","enum":["wait","list","status","stop"]},
    "wait_ms":{"type":"integer","minimum":0,"description":"wait: most time to block; 0 polls."},
    "ids":{"type":["string","array"],"items":{"type":"string"},"maxItems":32,"description":"wait: only these handles (default all). status, stop: one or more handle ids."},
    "messages":{"type":"string","description":"wait: optional reply shown to the user while you keep waiting; answers a user message from an interrupted wait."},
    "state":{"type":"string","enum":["active","done","failed","stopped","timed_out","lost","all"],"description":"list: default active."},
    "kind":{"type":"string","description":"list: process, subagent, ..."},
    "limit":{"type":"integer","minimum":1,"description":"list: page size."},
    "cursor":{"type":"string","description":"list: from the previous page."},
    "full_tail":{"type":"boolean","description":"wait, list, status: re-show each live handle's newest output or activity, not only what is new."}
  },
  "required":[],
  "additionalProperties":false
}`)

// asyncActionFields are the fields each action accepts besides action itself. status and stop
// also take id from a direct call (not through the catalog's normalization, which turns id
// into ids, I4).
var asyncActionFields = map[string][]string{
	asyncActionWait:   {"wait_ms", "ids", "messages", "full_tail"},
	asyncActionList:   {"state", "kind", "limit", "cursor", "full_tail"},
	asyncActionStatus: {"ids", "id", "full_tail"},
	asyncActionStop:   {"ids", "id"},
}

var asyncFieldNames = []string{"wait_ms", "ids", "messages", "id", "state", "kind", "limit", "cursor", "full_tail"}

// NewAsyncTool is the one tool that waits for, lists, inspects and stops the handles that
// the start tools (process, ...) return. It acts only on the calling session's handles.
func NewAsyncTool(host *AsyncHost) (tools.Tool, error) {
	validator, err := tools.CompileSchema(asyncInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native async schema: %w", err)
	}
	if host == nil {
		return tools.Tool{}, errors.New("native async tool needs an async host")
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          asyncToolID,
			Source:      "native",
			Name:        "async",
			Description: asyncDescription,
			InputSchema: append(json.RawMessage(nil), asyncInputSchema...),
		},
		Validator:        validator,
		ExampleOperation: json.RawMessage(`{"action":"wait","wait_ms":10000}`),
		// wait, list and status change nothing and may run beside other read-only calls;
		// a stop is serialized (see MayChangeFiles).
		ReadOnly:           true,
		MayChangeFiles:     func(arguments map[string]any) bool { return asyncActionFor(arguments) == asyncActionStop },
		NormalizeArguments: normalizeAsyncArguments,
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return executeAsync(ctx, host, arguments, execution)
		},
	}, nil
}

const asyncDescription = "Manage background work started by other tools. wait: block until at least one handle finishes and return every finished one. list: your handles, active by default. status: one or more handles. stop: end one or more handles. A start that returned a handle id is still running; collect it with wait in a later call. If wait returns user, reply via async(action=\"wait\", messages=...) while handles remain active; send a normal assistant message only when all work is done or the run should end."

func normalizeAsyncArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "action", "operation", "op")
	for _, key := range []string{"action", "id", "state", "kind", "cursor", "messages"} {
		if value, ok := normalized[key].(string); ok {
			normalized[key] = strings.TrimSpace(value)
		}
	}
	if action, ok := normalized["action"].(string); ok {
		action = strings.ToLower(action)
		switch action {
		case "kill", "cancel", "terminate":
			action = asyncActionStop
		case "info", "get":
			action = asyncActionStatus
		}
		normalized["action"] = action
	}
	tools.NormalizeEnum(normalized, "state", "_")
	tools.NormalizeIntMin(normalized, "wait_ms", 0)
	tools.NormalizeIntMin(normalized, "limit", 1)
	// A bare id asks for that handle's status. It is inferred here, before id becomes ids,
	// because ids alone means wait.
	if action, _ := normalized["action"].(string); action == "" {
		_, hasWait := normalized["wait_ms"]
		_, hasIDs := normalized["ids"]
		_, hasID := normalized["id"]
		if !hasWait && !hasIDs && hasID {
			normalized["action"] = asyncActionStatus
		}
	}
	// I4: one handle id, as id or as a scalar ids, is ids. An id next to an equal single ids is
	// dropped; one next to different ids is kept for the schema to refuse.
	tools.NormalizeScalarToArray(normalized, "ids")
	if id, hasID := normalized["id"]; hasID {
		ids, hasIDs := normalized["ids"]
		if !hasIDs {
			normalized["ids"] = []any{id}
			delete(normalized, "id")
		} else if list, ok := ids.([]any); ok && len(list) == 1 && sameAsyncID(id, list[0]) {
			delete(normalized, "id")
		}
	}
	return normalized
}

func sameAsyncID(a, b any) bool {
	left, leftText := a.(string)
	right, rightText := b.(string)
	return leftText && rightText && strings.TrimSpace(left) == strings.TrimSpace(right)
}

// asyncActionFor is the action of a call: explicit, else inferred. Nothing at all is a
// list, never a wait, so a bare call cannot block.
func asyncActionFor(arguments map[string]any) string {
	if action, _ := arguments["action"].(string); action != "" {
		return action
	}
	_, hasWait := arguments["wait_ms"]
	_, hasIDs := arguments["ids"]
	_, hasID := arguments["id"]
	switch {
	case hasWait || hasIDs:
		return asyncActionWait
	case hasID:
		return asyncActionStatus
	default:
		return asyncActionList
	}
}

func executeAsync(ctx context.Context, host *AsyncHost, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	callID := execution.CallID
	action := asyncActionFor(arguments)
	allowed, known := asyncActionFields[action]
	if !known {
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_action", "action must be wait, list, status or stop")
		res.Fix = map[string]any{"one_of": []string{asyncActionWait, asyncActionList, asyncActionStatus, asyncActionStop}}
		return res, nil
	}
	for _, field := range asyncFieldNames {
		if _, present := arguments[field]; present && !containsName(allowed, field) {
			msg := fmt.Sprintf("%s does not accept %s", action, field)
			res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_field", msg, tools.Information{Key: "field", Value: field})
			res.Msg = msg
			res.Head = []tools.Information{{Key: "field", Value: field}}
			return res, nil
		}
	}
	manager := host.Manager()
	cfg := host.Config()
	const omitPath = true
	// full_tail shows the newest output or activity of each live handle again from the start of
	// what is kept, not only what is new since the last call; the cursors still move to the end.
	fullTail, _ := arguments["full_tail"].(bool)
	// A sub-agent's async tool sees only the handles its own run owns.
	owner := execution.SessionKey
	if execution.ProcessOwner != "" {
		owner = execution.ProcessOwner
	}
	switch action {
	case asyncActionWait:
		var ids []string
		if raw, ok := arguments["ids"].([]any); ok {
			for _, item := range raw {
				if id, ok := item.(string); ok && strings.TrimSpace(id) != "" {
					ids = append(ids, strings.TrimSpace(id))
				}
			}
		}
		var waitMs *int64
		if value, ok := safeInteger(arguments["wait_ms"]); ok {
			waitMs = &value
		}
		messages := asyncText(arguments["messages"])
		if len(messages) > asyncMaxMessagesBytes {
			msg := fmt.Sprintf("messages must be at most %d bytes", asyncMaxMessagesBytes)
			res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_messages", msg)
			res.Msg = msg
			return res, nil
		}
		effectiveWait := cfg.WaitDuration(waitMs)
		// Only a wait that blocks is a wait edge: a poll (wait_ms 0) returns at once and closes no
		// loop. A blocking wait that would close one is refused before anything of it starts.
		endWaits := func() {}
		if effectiveWait > 0 {
			var err error
			if endWaits, err = host.beginProfileMessageWaits(owner, ids); err != nil {
				code, msg := "async_wait_failed", err.Error()
				if errors.Is(err, ErrProfileCycle) {
					code, msg = "profile_cycle", "This wait would form a cycle: a profile it waits for is itself blocked, directly or through others, on this one, so it could only end by timeout"
				}
				res := tools.ExecutionErrorResult(callID, tools.StatusError, code, msg)
				res.Msg = msg
				return res, nil
			}
		}
		if execution.WaitControl != nil && messages != "" {
			execution.WaitControl.PublishMessages(callID, messages)
		}
		canStop := cfg.WaitingConversation.Enabled &&
			execution.WaitControl != nil &&
			effectiveWait > 0 &&
			(effectiveWait >= time.Duration(cfg.WaitingConversation.MinWaitMs)*time.Millisecond ||
				messages != "" ||
				execution.WaitControl.IsConversationActive())
		var (
			releaseCh     <-chan struct{}
			onWait        func()
			session       tools.WaitControlSession
			stopForwarder chan struct{}
			forwarderWG   sync.WaitGroup
		)
		if canStop {
			ch := make(chan struct{})
			releaseCh = ch
			stopForwarder = make(chan struct{})
			onWait = func() {
				now := time.Now()
				s, ok := execution.WaitControl.StartWait(tools.WaitControlRegistration{
					CallID:          callID,
					EffectiveWaitMs: effectiveWait.Milliseconds(),
					StartedAt:       now,
					DeadlineAt:      now.Add(effectiveWait),
					Messages:        messages,
				})
				if !ok || s == nil {
					return
				}
				session = s
				rel := s.Release()
				if rel == nil {
					return
				}
				forwarderWG.Add(1)
				go func() {
					defer forwarderWG.Done()
					select {
					case <-rel:
						close(ch)
					case <-stopForwarder:
					}
				}()
			}
		}
		result, err := manager.WaitWithRelease(ctx, owner, ids, effectiveWait, releaseCh, onWait)
		endWaits()
		if stopForwarder != nil {
			close(stopForwarder)
			forwarderWG.Wait()
		}
		var settlement tools.WaitControlSettlement
		if session != nil {
			settlement = session.Finish(result.Released)
		}
		switch {
		case errors.Is(err, asyncmgr.ErrUnknownHandle):
			return asyncUnknownHandle(callID, err), nil
		case err != nil && (ctx.Err() != nil):
			return tools.Result{}, ctx.Err()
		case err != nil:
			res := tools.ExecutionErrorResult(callID, tools.StatusError, "async_wait_failed", err.Error())
			res.Msg = err.Error()
			return res, nil
		}
		blocks := host.latestBlocksFor(owner, host.liveHandleIDs(owner, ids), omitPath, fullTail)
		summary := fmt.Sprintf("%d signal(s), %d pending", len(result.Signals), result.Pending)
		if settlement.UserReleased {
			summary = userReleasedWaitSummary(settlement.Message, result.Pending)
		}

		var head []tools.Information
		if result.Pending > 0 {
			head = append(head, tools.Information{Key: "pending", Value: result.Pending})
		}
		if result.More {
			head = append(head, tools.Information{Key: "more", Value: true})
		}
		if result.Dropped > 0 {
			head = append(head, tools.Information{Key: "dropped", Value: result.Dropped})
		}
		if settlement.UserReleased {
			msg := settlement.Message
			head = append(head, tools.Information{Key: "user", Value: &msg})
		}
		sections := make([]string, 0, len(result.Signals)+len(blocks))
		for _, sig := range result.Signals {
			sections = append(sections, formatAsyncEntryBlock(withRefState(sig)))
		}
		sections = append(sections, formatAsyncLatestBlocks(blocks)...)
		meta := tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, Summary: summary}
		if settlement.UserReleased {
			elapsed, remaining := settlement.ElapsedMs, settlement.RemainingMs
			meta.Conversation = &tools.AsyncConversation{Reason: "user_released_wait", Message: settlement.Message, ElapsedMS: &elapsed, RemainingMS: &remaining}
		}
		return tools.Result{
			Head: head,
			Body: strings.Join(sections, "\n\n"),
			Meta: meta,
		}, nil
	case asyncActionList:
		limit := int64(0)
		if value, ok := safeInteger(arguments["limit"]); ok {
			limit = value
		}
		query := asyncmgr.ListQuery{
			Owner: owner, State: asyncText(arguments["state"]), Kind: asyncmgr.Kind(asyncText(arguments["kind"])),
			Limit: limit, Cursor: asyncText(arguments["cursor"]),
		}
		result, err := manager.List(query)
		if err != nil {
			res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_list", err.Error())
			res.Msg = err.Error()
			return res, nil
		}
		items := result.Items
		if items == nil {
			items = []asyncmgr.ListItem{}
		}
		var live []string
		for _, item := range items {
			if !item.State.Terminal() {
				live = append(live, item.ID)
			}
		}
		blocks := host.latestBlocksFor(owner, live, omitPath, fullTail)

		var head []tools.Information
		if result.Next != "" {
			next := map[string]any{
				"action": asyncActionList,
				"cursor": result.Next,
			}
			if query.State != "" {
				next["state"] = query.State
			}
			if query.Kind != "" {
				next["kind"] = string(query.Kind)
			}
			if query.Limit > 0 {
				next["limit"] = query.Limit
			}
			head = append(head, tools.Information{Key: "next", Value: next})
		}
		if result.Dropped > 0 {
			head = append(head, tools.Information{Key: "dropped", Value: result.Dropped})
		}
		itemLines := make([]string, 0, len(items))
		for _, item := range items {
			line := fmt.Sprintf("%s %s %s", item.ID, item.State, item.Kind)
			if item.Label != "" {
				line += ": " + item.Label
			}
			itemLines = append(itemLines, line)
		}
		var sections []string
		if len(itemLines) > 0 {
			sections = append(sections, strings.Join(itemLines, "\n"))
		}
		sections = append(sections, formatAsyncLatestBlocks(blocks)...)
		return tools.Result{
			Head: head,
			Body: strings.Join(sections, "\n\n"),
			Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
		}, nil
	}
	ids, ok := asyncTargetIDs(arguments)
	if !ok {
		msg := action + " requires one or more non-empty handle ids in ids"
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_target", msg)
		res.Msg = msg
		return res, nil
	}
	if len(ids) > 1 {
		if action == asyncActionStop {
			return asyncStopMany(ctx, manager, callID, owner, ids), nil
		}
		return asyncStatusMany(host, manager, callID, owner, ids, omitPath, fullTail), nil
	}
	id := ids[0]
	var entry asyncmgr.Entry
	var err error
	if action == asyncActionStatus {
		entry, err = manager.Status(owner, id)
	} else {
		if current, statusErr := manager.Status(owner, id); statusErr == nil && current.State == asyncmgr.StateLost {
			return tools.ExecutionErrorResult(callID, tools.StatusBlocked, "handle_lost", asyncLostStopMsg, tools.Information{Key: "id", Value: id}), nil
		}
		entry, err = manager.Stop(ctx, owner, id, asyncStopReason)
	}
	if errors.Is(err, asyncmgr.ErrUnknownHandle) {
		return asyncUnknownHandle(callID, err), nil
	}
	if errors.Is(err, asyncmgr.ErrForeignHandle) {
		return tools.ExecutionErrorResult(callID, tools.StatusBlocked, "handle_foreign", asyncForeignStopMsg, tools.Information{Key: "id", Value: id}), nil
	}
	if err != nil {
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "async_"+action+"_failed", err.Error())
		res.Msg = err.Error()
		return res, nil
	}
	summary := fmt.Sprintf("%s %s is %s", entry.Kind, entry.ID, entry.State)
	if action == asyncActionStatus {
		blocks := host.latestBlocksFor(owner, []string{id}, omitPath, fullTail)
		sections := make([]string, 0, 1+len(blocks))
		sections = append(sections, formatAsyncEntryBlock(withRefState(entry)))
		sections = append(sections, formatAsyncLatestBlocks(blocks)...)
		return tools.Result{
			Body: strings.Join(sections, "\n\n"),
			Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: string(entry.State), Summary: summary, Ref: entry.ID},
		}, nil
	}
	return tools.Result{
		Head: []tools.Information{{Key: "state", Value: string(entry.State)}},
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: string(entry.State), Summary: summary, Ref: entry.ID},
	}, nil
}

// withRefState is e with ref_error result_file_missing when the result file its ref names is
// gone (removed, or evicted by result_max_total_bytes); the handle's state and text are kept.
func withRefState(e asyncmgr.Entry) asyncmgr.Entry {
	if e.Ref == "" || e.RefError != "" {
		return e
	}
	if _, err := os.Stat(e.Ref); errors.Is(err, os.ErrNotExist) {
		e.RefError = refErrorFileMissing
	}
	return e
}

func formatAsyncEntryBlock(e asyncmgr.Entry) string {
	var header string
	switch {
	case e.State == asyncmgr.StateDone && e.OK:
		header = fmt.Sprintf("== %s done", e.ID)
	case e.State == asyncmgr.StateDone && !e.OK:
		switch {
		case e.Code != "" && e.Reason != "":
			header = fmt.Sprintf("== %s done (%s): %s", e.ID, e.Code, e.Reason)
		case e.Code != "":
			header = fmt.Sprintf("== %s done (%s)", e.ID, e.Code)
		case e.Reason != "":
			header = fmt.Sprintf("== %s done: %s", e.ID, e.Reason)
		default:
			header = fmt.Sprintf("== %s done (not ok)", e.ID)
		}
	case e.State.Terminal():
		switch {
		case e.Reason != "":
			header = fmt.Sprintf("== %s %s: %s", e.ID, e.State, e.Reason)
		case e.Code != "":
			header = fmt.Sprintf("== %s %s: %s", e.ID, e.State, e.Code)
		default:
			header = fmt.Sprintf("== %s %s", e.ID, e.State)
		}
	default:
		header = fmt.Sprintf("== %s %s", e.ID, e.State)
	}
	if e.Cut {
		header += " [cut]"
	}
	lines := []string{header}
	if e.RefError != "" {
		lines = append(lines, "ref_error: "+e.RefError)
	}
	if e.ResumedFrom != "" {
		lines = append(lines, "resumed_from: "+e.ResumedFrom)
	}
	if e.ConfigNote != "" {
		lines = append(lines, "config_note: "+e.ConfigNote)
	}
	if e.Summary != "" {
		lines = append(lines, e.Summary)
	}
	return strings.Join(lines, "\n")
}

func formatAsyncLatestBlocks(blocks []latestBlock) []string {
	out := make([]string, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, fmt.Sprintf("== %s latest\n%s", b.ID, b.Text))
	}
	return out
}

func userReleasedWaitSummary(message string, pending int) string {
	if message != "" {
		if pending == 0 {
			return fmt.Sprintf("User stopped this async wait and has a message for you: %q\nAll waited handles have now finished (0 pending). Answer the user directly or start any next step.", message)
		}
		return fmt.Sprintf("User stopped this async wait and has a message for you: %q\nBackground handles are still running (%d pending). Reply to the user by calling async(action=\"wait\", wait_ms=..., messages=\"...\") so your reply pops up in the UI while you keep waiting.", message, pending)
	}
	return fmt.Sprintf("User stopped this async wait without a message (%d pending). Check the latest status and either reply/continue via async(action=\"wait\", ...) or finish if appropriate.", pending)
}

// asyncTargetIDs are the handles a status or stop names: ids (or, for a direct call without ids, id)
// holding one or more non-empty ids, trimmed and deduplicated in first-seen order. An empty
// list, a non-text element or a blank id makes the whole call invalid.
func asyncTargetIDs(arguments map[string]any) ([]string, bool) {
	raw, has := arguments["ids"]
	if !has {
		raw = arguments["id"]
	}
	var items []any
	switch typed := raw.(type) {
	case string:
		items = []any{typed}
	case []string:
		for _, item := range typed {
			items = append(items, item)
		}
	case []any:
		items = typed
	}
	if len(items) == 0 {
		return nil, false
	}
	ids := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		id := asyncText(item)
		if id == "" {
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, true
}

// asyncStopOutcome is what a stop of one handle of a batch came to: its state, or the error
// code, status and message a single stop of it would have returned.
type asyncStopOutcome struct {
	id     string
	state  asyncmgr.State
	code   string
	status tools.Status
	msg    string
}

func (o asyncStopOutcome) failed() bool { return o.code != "" }

func (o *asyncStopOutcome) fail(err error) {
	switch {
	case errors.Is(err, asyncmgr.ErrUnknownHandle):
		o.code, o.status, o.msg = "unknown_handle", tools.StatusNotFound, "No handle of yours has that id"
	case errors.Is(err, asyncmgr.ErrForeignHandle):
		o.code, o.status, o.msg = "handle_foreign", tools.StatusBlocked, asyncForeignStopMsg
	default:
		o.code, o.status, o.msg = "async_stop_failed", tools.StatusError, oneLine(err.Error())
	}
}

// asyncStopMany stops several handles (ids unique, in call order) with one shared stop wait.
// Handles lost to a previous backend are refused before the manager sees them, as a single
// stop does, so their unread signals stay. Each line of the body is one handle: "<id> <state>"
// or "<id> error (<code>): <msg>". A batch where some handles failed is still ok; one where
// all did is all_items_failed.
func asyncStopMany(ctx context.Context, manager *asyncmgr.Manager, callID, owner string, ids []string) tools.Result {
	outcomes := make([]asyncStopOutcome, len(ids))
	var rest []string
	var restAt []int
	for i, id := range ids {
		outcomes[i].id = id
		if current, err := manager.Status(owner, id); err == nil && current.State == asyncmgr.StateLost {
			outcomes[i].code, outcomes[i].status, outcomes[i].msg = "handle_lost", tools.StatusBlocked, asyncLostStopMsg
			continue
		}
		rest = append(rest, id)
		restAt = append(restAt, i)
	}
	for j, stopped := range manager.StopMany(ctx, owner, rest, asyncStopReason) {
		outcome := &outcomes[restAt[j]]
		if stopped.Err != nil {
			outcome.fail(stopped.Err)
			continue
		}
		outcome.state = stopped.Entry.State
	}
	lines := make([]string, len(outcomes))
	failedCount := 0
	var firstFailure tools.Status
	for i, outcome := range outcomes {
		if !outcome.failed() {
			lines[i] = fmt.Sprintf("%s %s", outcome.id, outcome.state)
			continue
		}
		if failedCount == 0 {
			firstFailure = outcome.status
		}
		failedCount++
		lines[i] = fmt.Sprintf("%s error (%s): %s", outcome.id, outcome.code, outcome.msg)
	}
	body := strings.Join(lines, "\n")
	okCount := len(outcomes) - failedCount
	if okCount == 0 {
		res := tools.ExecutionErrorResult(callID, firstFailure, "all_items_failed", "")
		res.Msg = fmt.Sprintf("none of the %d handles could be stopped", len(outcomes))
		res.Head = []tools.Information{{Key: "failed", Value: failedCount}}
		res.Body = body
		return res
	}
	head := []tools.Information{{Key: "ok", Value: okCount}}
	summary := fmt.Sprintf("stop: %d handles", okCount)
	if failedCount > 0 {
		head = append(head, tools.Information{Key: "failed", Value: failedCount})
		summary = fmt.Sprintf("stop: %d ok, %d failed", okCount, failedCount)
	}
	return tools.Result{
		Head: head,
		Body: body,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, Summary: summary},
	}
}

// asyncStatusMany reports several handles (ids unique, in call order) without waiting or
// consuming any unread signal. Each handle is one "== <id> ..." section of the body: its entry
// block, or "== <id> error (<code>): <msg>" when it cannot be inspected; the latest blocks of
// the live handles follow, sharing one latest_total_bytes budget. A batch where some handles
// failed is still ok; one where all did is all_items_failed.
func asyncStatusMany(host *AsyncHost, manager *asyncmgr.Manager, callID, owner string, ids []string, omitPath, fullTail bool) tools.Result {
	sections := make([]string, 0, len(ids))
	okIDs := make([]string, 0, len(ids))
	failedCount := 0
	var firstFailure tools.Status
	for _, id := range ids {
		entry, err := manager.Status(owner, id)
		if err == nil {
			sections = append(sections, formatAsyncEntryBlock(withRefState(entry)))
			okIDs = append(okIDs, id)
			continue
		}
		code, status, msg := "unknown_handle", tools.StatusNotFound, "No handle of yours has that id"
		if !errors.Is(err, asyncmgr.ErrUnknownHandle) {
			code, status, msg = "async_status_failed", tools.StatusError, oneLine(err.Error())
		}
		if failedCount == 0 {
			firstFailure = status
		}
		failedCount++
		sections = append(sections, fmt.Sprintf("== %s error (%s): %s", id, code, msg))
	}
	okCount := len(okIDs)
	if okCount > 0 {
		sections = append(sections, formatAsyncLatestBlocks(host.latestBlocksFor(owner, okIDs, omitPath, fullTail))...)
	}
	body := strings.Join(sections, "\n\n")
	if okCount == 0 {
		res := tools.ExecutionErrorResult(callID, firstFailure, "all_items_failed", "")
		res.Msg = fmt.Sprintf("none of the %d handles could be inspected", len(ids))
		res.Head = []tools.Information{{Key: "failed", Value: failedCount}}
		res.Body = body
		return res
	}
	head := []tools.Information{{Key: "ok", Value: okCount}}
	summary := fmt.Sprintf("status: %d handles", okCount)
	if failedCount > 0 {
		head = append(head, tools.Information{Key: "failed", Value: failedCount})
		summary = fmt.Sprintf("status: %d ok, %d failed", okCount, failedCount)
	}
	return tools.Result{
		Head: head,
		Body: body,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, Summary: summary},
	}
}

func asyncText(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func asyncUnknownHandle(callID string, err error) tools.Result {
	return tools.ExecutionErrorResult(callID, tools.StatusNotFound, "unknown_handle", "No handle of yours has that id", tools.Information{Key: "detail", Value: err.Error()})
}
