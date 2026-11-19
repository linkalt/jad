package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/tools"
)

// asyncKindRemoteSubagent is the handle kind of a sub-agent running on another JAD server.
const asyncKindRemoteSubagent asyncmgr.Kind = "remote_subagent"

// attachRemoteSubagent registers the driver of kind remote_subagent once. It shares the run
// table of profile_message: a remote run is the same object either way.
func (h *AsyncHost) attachRemoteSubagent() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.remoteSubagentSeen {
		return
	}
	h.remoteSubagentSeen = true
	_ = h.manager.AddDriver(&remoteSubagentDriver{host: h})
}

type remoteSubagentDriver struct{ host *AsyncHost }

func (d *remoteSubagentDriver) Kind() asyncmgr.Kind { return asyncKindRemoteSubagent }

func (d *remoteSubagentDriver) Stop(id, reason string) { d.host.stopProfileMessage(id, reason) }

func (d *remoteSubagentDriver) latest(id string, info latestInfo, prev any, cfg asyncmgr.Config, now time.Time) (string, any) {
	if remote, ok := d.host.profileMessageRun(id).(*remoteRun); ok {
		return remoteLatest(remote, info, now), prev
	}
	return "", prev
}

func (d *remoteSubagentDriver) Detail(id string, maxBytes int) string {
	run := d.host.profileMessageRun(id)
	if run == nil {
		return ""
	}
	text, _ := cutUTF8(run.Status(), int64(maxBytes))
	return text
}

// remoteAgentSettings is what the subagent tool knows about remotes.
type remoteAgentSettings struct {
	names     []string
	directory *remote.Directory
	timeout   time.Duration
	// snapshot is what the tool took from each allowed remote's entry when it was built, and never
	// changes: scheduling, the checkpoint, the handle decision and the start all judge a remote by it,
	// so an edit of the entry file between scheduling and start cannot give one call two answers.
	snapshot map[string]remoteSnapshot
}

// remoteSnapshot is one remote as the tool saw it when it was built. sameHost is true for a server on
// this machine (remoteOnThisHost), and for an entry that could not be read, which is not trusted to be
// anywhere else. address is the entry's address (remote.Entry.Address); it is only compared when sameHost
// is false.
type remoteSnapshot struct {
	sameHost bool
	address  string
}

// takeRemoteSnapshot reads each allowed remote's entry once.
func takeRemoteSnapshot(directory *remote.Directory, names []string) map[string]remoteSnapshot {
	snapshot := make(map[string]remoteSnapshot, len(names))
	for _, name := range names {
		entry, err := directory.Entry(name)
		if err != nil {
			snapshot[name] = remoteSnapshot{sameHost: true}
			continue
		}
		snapshot[name] = remoteSnapshot{sameHost: remoteOnThisHost(entry), address: entry.Address()}
	}
	return snapshot
}

func (r remoteAgentSettings) allowed(name string) bool { return slices.Contains(r.names, name) }

// remoteListText is appended to the tool description when the session enables remotes. onThisHost are
// the remotes whose server runs on this machine (remoteSharesHost): a call to one can change this
// machine's files, so the model is told it runs to its end.
func remoteListText(names, onThisHost []string) string {
	if len(names) == 0 {
		return ""
	}
	text := "\nRemote agents on other JAD servers are written agent: remote:<name>/<session>/<category>/<profile>/<agent> (remotes: " + strings.Join(names, ", ") + "); the session names the profile whose agent list applies, and the remote decides what you may reach."
	if len(onThisHost) > 0 {
		text += " A remote whose server runs on this machine (" + strings.Join(onThisHost, ", ") + ") is [can change files; runs to its end]: it is never handed off, whatever wait_ms says."
	}
	return text
}

// remoteOnThisHost reports whether the remote's server runs on this machine (remote.Entry.SameHost). It
// is a variable so a test can place a loopback test server on another machine; production never sets it.
var remoteOnThisHost = func(entry remote.Entry) bool { return entry.SameHost() }

// startRemote starts a sub-agent on a remote server and follows it as a handle of the async
// tool, or inline when the call cannot collect a handle later.
func (s *subagentTool) startRemote(ctx context.Context, callID, reference, task string, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	name, _, _ := remote.Split(reference)
	if s.depthExceeded(execution.RunDepth()) {
		return depthExceededError(callID), nil
	}
	if len(s.remotes.names) == 0 || s.remotes.directory == nil {
		return tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "remote_unavailable",
			"This session does not enable remote agents (tools.native.subagent.remotes; in the workspace layout each binding also needs a key in remote_keys)"), nil
	}
	if !s.remotes.allowed(name) {
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "unknown_remote",
			fmt.Sprintf("Remote %s is not available for agents", name),
			tools.Information{Key: "available", Value: strings.Join(s.remotes.names, ", ")})
		if len(s.remotes.names) > 0 {
			res.Fix = map[string]any{"one_of": boundedChoices(s.remotes.names, 20)}
		}
		return res, nil
	}
	target, err := s.remotes.directory.ParseSubagent(reference)
	if err != nil {
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "bad_remote_reference", err.Error())
		res.Msg = err.Error()
		return res, nil
	}
	resume, hasResume := arguments["resume"].(string)
	if hasResume && resume != "" {
		remoteRun, problem := remoteResumeReference(resume, name)
		if problem != "" {
			res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "bad_resume", problem)
			res.Msg = problem
			return res, nil
		}
		arguments = withResume(arguments, remoteRun)
	}
	entry, err := s.remotes.directory.Entry(name)
	if err != nil {
		msg := remoteProblem(name, err)
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "remote_unavailable", msg)
		res.Retry = true
		res.Msg = msg
		return res, nil
	}
	// The call was scheduled and checkpointed by the snapshot (remoteSharesHost). A remote the snapshot
	// put on another machine is started only at the address it had then: an edit that moved it, to this
	// machine or anywhere, is refused rather than run as a reader that may now write here. A remote the
	// snapshot put on this machine is already treated as a writer, whatever the file says now.
	snapshot := s.remotes.snapshot[name]
	if !snapshot.sameHost && entry.Address() != snapshot.address {
		return tools.ExecutionErrorResult(callID, tools.StatusError, "remote_changed",
			fmt.Sprintf("The entry of remote %s now reaches another address than the one this run was prepared with, so the call was not started. Start a new run to use the edited entry", name)), nil
	}
	if !entry.Allows(target.Scope()) {
		return tools.ExecutionErrorResult(callID, tools.StatusForbidden, "remote_not_allowed",
			fmt.Sprintf("Agent %s is not among the agents this session may reach on remote %s", target.Scope(), name)), nil
	}
	owner, canHandle := handleOwner(execution)
	// A server on this machine may change the files this call's checkpoint and ordered slot cover
	// (remoteSharesHost), so the call waits for its end as a local writer does and is never handed
	// off: a handle would outlive both. The wait ends with the remote run, which the remote timeout
	// bounds, or with the call's cancel, which stops it.
	handled := s.async != nil && canHandle && !snapshot.sameHost
	// Explicit tags are the call's own, already checked against this session's limits; tags a
	// resume inherits are the remote's, which resolves them by its own limits.
	tagsValue, hasTags := arguments["tags"]
	var tags []string
	if hasTags {
		explicit, ok := taskStringArray(tagsValue, s.settings.MaxTags, s.settings.MaxTagChars)
		if !ok {
			return tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_tags", "Sub-agent tags must be a string array within the configured limits"), nil
		}
		tags = append([]string{}, explicit...)
	}
	// The client is made for the entry checked above, not for the file as it is by now.
	var client *remote.Client
	handleTags := tags
	if resume, _ := arguments["resume"].(string); handled && resume != "" && !hasTags {
		// A handle shows its tags from its registration on, so a resume that inherits them reads
		// them from its source first. A source the remote no longer keeps (404) is still resumable
		// there: the handle then goes untagged, and the results carry the run's tags.
		if client, err = s.remotes.directory.ClientFor(entry); err != nil {
			return s.renderRemoteFailure(callID, target, &RemoteFailedError{Code: "remote_unavailable", Message: remoteProblem(name, err)}), nil
		}
		source, err := client.PollRun(ctx, resume, 0)
		var failure *remote.Error
		switch {
		case err == nil:
			handleTags = source.Tags
		case ctx.Err() != nil:
			return tools.Result{}, ctx.Err()
		case errors.As(err, &failure) && failure.Status == http.StatusNotFound:
		default:
			return s.renderRemoteFailure(callID, target, startError(name, err)), nil
		}
	}
	var id string
	if handled {
		random := make([]byte, 4)
		if _, err := rand.Read(random); err != nil {
			return tools.ExecutionErrorResult(callID, tools.StatusError, "spawn_failed", "The run id could not be created"), nil
		}
		id = "rs_" + hex.EncodeToString(random)
		if err := s.async.registerProfileMessage(id, asyncmgr.Registration{ID: id, Owner: owner, Kind: asyncKindRemoteSubagent, Label: handleLabel(target.String() + ": " + oneLine(task)), Lineage: RunLineageOf(ctx), Tags: handleTags}); err != nil {
			code := registerErrorCode(err)
			res := tools.ExecutionErrorResult(callID, tools.StatusError, code, err.Error())
			res.Retry = code == "async_capacity_reached"
			return res, nil
		}
	}
	// A nested remote start takes its place in the run caps the way a local one does, and gives
	// it back when the run ends or when no run starts. A top-level start is not nested, so it
	// takes none.
	var reservation *remoteReservation
	if admission := s.admissionFor(execution); admission.nested() {
		reservation, err = s.manager.reserveRemote(admission)
		if err != nil {
			if handled {
				s.async.abandonProfileMessage(id)
				_, _ = s.async.Manager().Complete(id, asyncmgr.Result{State: asyncmgr.StateFailed, Reason: boundedReason(err.Error())})
				s.async.Manager().MarkRead(owner, id)
			}
			return refuseRemoteCap(callID, err), nil
		}
	}
	body := map[string]any{"session": target.WireSession(), "profile": target.Profile, "agent": target.Agent, "task": task}
	if resume, _ := arguments["resume"].(string); resume != "" {
		body["resume"] = resume
	}
	// Absent tags are left out, so a server that predates tags still takes the call; an explicit
	// clear is sent as [] and never as null. A server that refuses tags is not asked again without.
	if hasTags {
		body["tags"] = tags
	}
	// A panic before the run takes the reservation gives it back; once the run has it, the run's
	// end does.
	handedOver := false
	defer func() {
		if reservation != nil && !handedOver {
			s.manager.releaseRemote(reservation)
		}
	}()
	var run *remoteRun
	if client == nil {
		client, err = s.remotes.directory.ClientFor(entry)
	}
	if err != nil {
		err = &RemoteFailedError{Code: "remote_unavailable", Message: remoteProblem(name, err)}
	} else {
		run, err = startRemoteRunOn(ctx, s.remotes.directory, client, target, "subagents", body, execution.RemoteHops+1, s.remotes.timeout, "agent")
	}
	if err != nil {
		if handled {
			s.async.abandonProfileMessage(id)
			_, _ = s.async.Manager().Complete(id, asyncmgr.Result{State: asyncmgr.StateFailed, Reason: boundedReason(err.Error())})
			s.async.Manager().MarkRead(owner, id)
		}
		if ctx.Err() != nil {
			return tools.Result{}, ctx.Err()
		}
		return s.renderRemoteFailure(callID, target, err), nil
	}
	if reservation != nil {
		// The run's end gives the places back on every path: completion, failure, stop, timeout
		// and cancel all end in run.Done.
		handedOver = true
		s.manager.remoteEnds.Add(1)
		go func() {
			defer s.manager.remoteEnds.Done()
			<-run.Done()
			if f := beforeRemoteBackgroundRelease; f != nil {
				f()
			}
			s.manager.releaseRemote(reservation)
		}()
	}
	if !handled {
		select {
		case <-run.Done():
			// The places are given back before the reply, so a caller that reads the count
			// after the reply sees them free.
			if reservation != nil {
				s.manager.releaseRemote(reservation)
			}
		case <-ctx.Done():
			run.Stop("caller_cancelled")
			return tools.Result{}, ctx.Err()
		}
		return s.renderRemoteOutcome(callID, target, run.Reference(), run.Tags(), run.Outcome()), nil
	}
	if reason := s.async.setProfileMessageRun(id, run); reason != "" {
		run.Stop(reason)
	}
	ended := make(chan struct{})
	s.manager.remoteEnds.Add(1)
	go func() {
		defer close(ended)
		defer s.manager.remoteEnds.Done()
		<-run.Done()
		if reservation != nil {
			s.manager.releaseRemote(reservation)
		}
		if f := beforeRemoteAsyncComplete; f != nil {
			f()
		}
		outcome := run.Outcome()
		s.async.dropProfileMessageRun(id)
		result := s.remoteAsyncResult(target, outcome)
		// The remote's whole answer is read from its result route when its view cut it.
		s.async.saveFinal(string(asyncKindRemoteSubagent), id, outcome, &result)
		_, _ = s.async.Manager().Complete(id, result)
	}()
	s.async.Manager().MarkRunning(id)
	timer := time.NewTimer(s.blockFor(arguments, execution))
	defer timer.Stop()
	select {
	case <-ended:
		s.async.Manager().MarkRead(owner, id)
		return s.renderRemoteOutcome(callID, target, run.Reference(), run.Tags(), run.Outcome()), nil
	case <-timer.C:
	case <-ctx.Done():
		return tools.Result{}, ctx.Err()
	}
	select {
	case <-ended:
		s.async.Manager().MarkRead(owner, id)
		return s.renderRemoteOutcome(callID, target, run.Reference(), run.Tags(), run.Outcome()), nil
	default:
	}
	latestText := s.async.latestText(owner, id)
	var latest []tools.Information
	if latestText != "" {
		latest = []tools.Information{{Key: "latest", Value: latestText}}
	}
	v1 := tools.ResultOptions{
		ID:     callID,
		Status: tools.StatusOK,
		Summary: fmt.Sprintf("Agent %s is still running (run %s). Do not start the task again: use the async tool with id %s to wait for the answer (action wait), look at it (status) or cancel it (stop)",
			target.String(), id, id),
		Information: append(append(append([]tools.Information{{Key: "run", Value: id}, {Key: "state", Value: "running"}}, remoteRunInformation(run.Reference())...), remoteTagsInformation(run.Tags())...), latest...),
	}
	head := []tools.Information{{Key: "run", Value: id}}
	if ref := run.Reference(); ref != "" {
		head = append(head, tools.Information{Key: "remote_run", Value: ref})
	}
	return tools.Result{
		Head: head,
		Body: latestText,
		Meta: withRemoteRunMeta(tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: subagentRunRunning}, target, run.Tags(), v1.Summary, false),
		V1:   &v1,
	}, nil
}

// beforeRemoteBackgroundRelease and beforeRemoteAsyncComplete are test seams: nil in production. A
// test sets one to hold a remote run's release or completion at that point, to read the state the
// caller would see there. The background release is the one that runs when the run ends with no
// reply waiting on it; the completion runs once the async handle is about to complete.
var (
	beforeRemoteBackgroundRelease func()
	beforeRemoteAsyncComplete     func()
)

// remoteRunReference is the form remote_run and the resume argument take: "<name>/rr_…", the
// remote's own run id (16 lowercase hex digits).
var remoteRunReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}/rr_[0-9a-f]{16}$`)

// remoteResumeReference reads the resume argument of a remote call: "<name>/rr_…", the form
// remote_run shows, where name is the remote the call names. It returns the id the serving host
// knows the run by ("rr_…"), or the problem with the expected form. Nothing is sent before this.
func remoteResumeReference(resume, name string) (id, problem string) {
	expected := "the resume of a remote run is <name>/rr_… where name is the remote this agent is on (" + name + "), for example " + name + "/rr_0123456789abcdef"
	remoteName, runID, found := strings.Cut(resume, "/")
	if !found || remoteName != name || !remoteRunReference.MatchString(name+"/"+runID) {
		return "", expected
	}
	return runID, ""
}

// withResume returns the call's arguments with resume set to the id the serving host knows,
// so the body carries rr_… and the remote name is not sent twice.
func withResume(arguments map[string]any, id string) map[string]any {
	copied := make(map[string]any, len(arguments))
	for key, value := range arguments {
		copied[key] = value
	}
	copied["resume"] = id
	return copied
}

// refuseRemoteCap is the error a nested remote start gets when the run caps or the depth refuse
// it. The depth keeps its own code; a cap is subagent_limit_reached, as a local start's is.
func refuseRemoteCap(callID string, err error) tools.Result {
	if errors.Is(err, errSubagentDepth) {
		return depthExceededError(callID)
	}
	if errors.Is(err, ErrRunTreeParentGone) {
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_unavailable", err.Error())
		res.Msg = err.Error()
		return res
	}
	res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_limit_reached", err.Error())
	res.Retry = true
	res.Msg = err.Error()
	return res
}

// remoteRunInformation names the remote run a result is about, as "<name>/rr_…" under remote_run
// (design_remote.md 3.1). It is empty when no run was created: a refused or failed start has no
// trace, and a run's trace is set on every outcome of a run that existed.
func remoteRunInformation(reference string) []tools.Information {
	if reference == "" {
		return nil
	}
	return []tools.Information{{Key: "remote_run", Value: reference}}
}

// remoteResumeInformation names the run a remote resume continued and carries its config note, as
// a local resumed run does. It is empty for a run that did not resume another.
func remoteResumeInformation(resumedFrom, configNote string) []tools.Information {
	var information []tools.Information
	if resumedFrom != "" {
		information = append(information, tools.Information{Key: "resumed_from", Value: resumedFrom})
	}
	if configNote != "" {
		information = append(information, tools.Information{Key: "config_note", Value: configNote})
	}
	return information
}

// remoteTagsInformation is the tags of a remote run, as the remote resolved them, under tags; it
// is empty for an untagged run, so an untagged result is as it was before tags.
func remoteTagsInformation(tags []string) []tools.Information {
	if len(tags) == 0 {
		return nil
	}
	return []tools.Information{{Key: "tags", Value: append([]string(nil), tags...)}}
}

func (s *subagentTool) renderRemoteFailure(callID string, target remote.Target, err error, information ...tools.Information) tools.Result {
	code, message := remoteSubagentFailure(target, err, s.remotes.timeout)
	res := tools.ExecutionErrorResult(callID, tools.StatusError, code, message, information...)
	res.Retry = code == "subagent_timeout" || code == "subagent_busy" || code == "remote_unavailable"
	var busy *ProfileBusyError
	var failed *RemoteFailedError
	var profileFailed *ProfileFailedError
	switch {
	case errors.Is(err, ErrProfileStopped):
		res.Meta.State = subagentRunStopped
	case errors.Is(err, ErrProfileTimeout):
		res.Meta.State = subagentRunTimedOut
	case errors.Is(err, ErrRemoteLost):
		res.Meta.State = subagentRunLost
	case errors.Is(err, ErrProfileNoAnswer), errors.As(err, &busy):
		res.Meta.State = subagentRunFailed
	case errors.As(err, &failed):
		res.Msg = failed.Message
		res.Meta.State = subagentRunFailed
	case errors.As(err, &profileFailed):
		if profileFailed.Message != "" {
			res.Msg = boundedReason(profileFailed.Message)
		}
		res.Meta.State = subagentRunFailed
	default:
		res.Meta.State = subagentRunFailed
	}
	res.Meta.Agent = target.String()
	res.Meta.Summary = res.V1.Summary
	return res
}

// withRemoteRunMeta adds the UI-only facts of a remote run to meta, as withSubagentRunMeta does
// for a local one: the agent reference, the run's tags, the one-line summary, and whether the
// shown text was cut. A remote run's transcript lives on the remote, so none is named.
func withRemoteRunMeta(meta tools.ToolMeta, target remote.Target, tags []string, summary string, truncated bool) tools.ToolMeta {
	meta.Agent = target.String()
	meta.Tags = nil
	if len(tags) > 0 {
		meta.Tags = append([]string(nil), tags...)
	}
	meta.Summary = summary
	meta.Truncated = truncated
	return meta
}

// remoteSubagentFailure names a remote sub-agent that did not end in an answer.
func remoteSubagentFailure(target remote.Target, err error, timeout time.Duration) (code, message string) {
	reference := target.String()
	var busy *ProfileBusyError
	var failed *RemoteFailedError
	var profileFailed *ProfileFailedError
	switch {
	case errors.Is(err, ErrProfileStopped):
		return "subagent_stopped", fmt.Sprintf("Agent %s was stopped", reference)
	case errors.Is(err, ErrProfileTimeout):
		return "subagent_timeout", fmt.Sprintf("Agent %s did not finish within %d ms", reference, timeout.Milliseconds())
	case errors.Is(err, ErrRemoteLost):
		return "remote_lost", fmt.Sprintf("Agent %s was lost: the remote could not be reached. It may still be running there; check the remote's transcripts before starting the task again", reference)
	case errors.Is(err, ErrProfileNoAnswer):
		return "subagent_empty_result", fmt.Sprintf("Agent %s finished without an answer", reference)
	case errors.As(err, &busy):
		return "subagent_busy", fmt.Sprintf("The remote has no free place for agent %s; try again later", reference)
	case errors.As(err, &failed):
		return failed.Code, failed.Message
	case errors.As(err, &profileFailed):
		message := fmt.Sprintf("Agent %s failed", reference)
		if profileFailed.Message != "" {
			message += ": " + profileFailed.Message
		}
		return "subagent_failed", message
	}
	return "subagent_failed", fmt.Sprintf("Agent %s failed", reference)
}

func remoteOutcomeHead(reference, resumedFrom, configNote string, wt *DelegatedWorktreeResult, cut bool) []tools.Information {
	var head []tools.Information
	if reference != "" {
		head = append(head, tools.Information{Key: "remote_run", Value: reference})
	}
	if resumedFrom != "" {
		head = append(head, tools.Information{Key: "resumed_from", Value: resumedFrom})
	}
	if configNote != "" {
		head = append(head, tools.Information{Key: "config_note", Value: configNote})
	}
	if wt != nil {
		v2 := wt.v2
		if v2 == nil {
			v2 = worktreeV2FromInformation(wt.Information)
		}
		if v2 != nil {
			head = append(head, tools.Information{Key: "worktree", Value: v2})
		}
	}
	if cut {
		head = append(head, tools.Information{Key: "cut", Value: true})
	}
	return head
}

func (s *subagentTool) renderRemoteOutcome(callID string, target remote.Target, reference string, tags []string, outcome ProfileMessageOutcome) tools.Result {
	text, cut := cutUTF8(strings.TrimSpace(outcome.Text), s.settings.ResultMaxBytes)
	resumed := append(remoteResumeInformation(outcome.ResumedFrom, outcome.ConfigNote), remoteTagsInformation(tags)...)
	if outcome.Err != nil {
		if errors.Is(outcome.Err, ErrProfileStopped) && text != "" {
			v1 := tools.ResultOptions{
				ID: callID, Status: tools.StatusOK,
				Summary:     fmt.Sprintf("Agent %s was stopped%s", target.String(), stopReasonNote(subagentRunView{reason: outcome.Reason})),
				Information: append(append([]tools.Information{{Key: "partial", Value: true}}, resumed...), outcome.worktreeInformation()...),
				Content:     &tools.Content{Encoding: "utf8", Text: text},
			}
			head := append([]tools.Information{{Key: "state", Value: subagentRunStopped}}, remoteOutcomeHead(reference, outcome.ResumedFrom, outcome.ConfigNote, outcome.Worktree, cut || outcome.Cut)...)
			return tools.Result{
				Head: head,
				Body: text,
				Meta: withRemoteRunMeta(tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: subagentRunStopped}, target, tags, v1.Summary, cut || outcome.Cut),
				V1:   &v1,
			}
		}
		partialBody := (errors.Is(outcome.Err, ErrProfileTimeout) || errors.Is(outcome.Err, ErrRemoteLost)) && text != ""
		res := s.renderRemoteFailure(callID, target, outcome.Err, append(resumed, outcome.worktreeInformation()...)...)
		res.Head = remoteOutcomeHead(reference, outcome.ResumedFrom, outcome.ConfigNote, outcome.Worktree, partialBody && (cut || outcome.Cut))
		if partialBody {
			res.Body = text
		}
		res.Meta = withRemoteRunMeta(res.Meta, target, tags, res.Meta.Summary, partialBody && (cut || outcome.Cut))
		return res
	}
	information := append([]tools.Information{{Key: "agent", Value: target.String()}}, remoteRunInformation(reference)...)
	information = append(information, resumed...)
	if cut || outcome.Cut {
		information = append(information, tools.Information{Key: "truncated", Value: true})
	}
	information = append(information, outcome.worktreeInformation()...)
	v1 := tools.ResultOptions{
		ID: callID, Status: tools.StatusOK,
		Summary:     fmt.Sprintf("Agent %s finished", target.String()),
		Information: information,
		Content:     &tools.Content{Encoding: "utf8", Text: text},
	}
	return tools.Result{
		Head: remoteOutcomeHead(reference, outcome.ResumedFrom, outcome.ConfigNote, outcome.Worktree, cut || outcome.Cut),
		Body: text,
		Meta: withRemoteRunMeta(tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: subagentRunDone}, target, tags, v1.Summary, cut || outcome.Cut),
		V1:   &v1,
	}
}

// remoteAsyncResult maps how a remote sub-agent ended to the unified async result.
func (s *subagentTool) remoteAsyncResult(target remote.Target, outcome ProfileMessageOutcome) asyncmgr.Result {
	text, cut := cutUTF8(strings.TrimSpace(outcome.Text), s.settings.ResultMaxBytes)
	result := asyncmgr.Result{Summary: text, Detail: text, Cut: cut || outcome.Cut, Reason: outcome.Reason, ResumedFrom: outcome.ResumedFrom, ConfigNote: outcome.ConfigNote}
	if text != "" {
		result.Bytes = int64(len(profileFinalText(outcome)))
	}
	// As a local isolated run's summary starts with its worktree line, which the delivered
	// text carries too.
	result.Summary, result.Detail = worktreeFirst(outcome.Worktree, text), worktreeFirst(outcome.Worktree, text)
	if outcome.Err == nil {
		result.State, result.OK = asyncmgr.StateDone, true
		return result
	}
	code, message := remoteSubagentFailure(target, outcome.Err, s.remotes.timeout)
	result.Code = code
	switch {
	case errors.Is(outcome.Err, ErrProfileStopped):
		result.State = asyncmgr.StateStopped
	case errors.Is(outcome.Err, ErrProfileTimeout):
		result.State = asyncmgr.StateTimedOut
	case errors.Is(outcome.Err, ErrRemoteLost):
		result.State = asyncmgr.StateLost
	default:
		result.State = asyncmgr.StateFailed
	}
	if result.Reason == "" || result.State == asyncmgr.StateFailed {
		result.Reason = boundedReason(message)
	}
	if text == "" {
		result.Summary, result.Detail = message, message
		if outcome.Worktree != nil && outcome.Worktree.Text != "" {
			result.Summary = outcome.Worktree.Text + "\n" + message
			result.Detail = result.Summary
		}
	}
	return result
}
