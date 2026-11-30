package remoteapi

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
)

// subagentRunIDPattern is a run id a request may name: a native sub-agent run ("sub_" and eight
// hex digits) or a remote run id this server minted ("rr_" and sixteen).
var subagentRunIDPattern = regexp.MustCompile(`^(sub_[0-9a-f]{8}|rr_[0-9a-f]{16})$`)

// subagentRunsTarget reads the query every subagent_runs route takes. extra lists the other keys
// the route reads (the transcript selectors), as handleTranscript's keys. A key outside session,
// profile and extra is a 400. The token's workspace qualifies the session, and a profile its globs
// do not reach answers like one that does not exist, so a token learns nothing of a profile it
// may not see. ok is false after the answer was written.
func (s *Server) subagentRunsTarget(w http.ResponseWriter, r *http.Request, token Token, extra map[string]string) (SubagentRunsRequest, bool) {
	query := r.URL.Query()
	for key := range query {
		if _, known := extra[key]; key != "session" && key != "profile" && !known {
			writeError(w, http.StatusBadRequest, "bad_request", key+" is not a subagent_runs key")
			return SubagentRunsRequest{}, false
		}
	}
	session, profile := query.Get("session"), query.Get("profile")
	if len(query["session"]) > 1 || len(query["profile"]) > 1 || !sessionPattern.MatchString(session) || !validTarget(profile) {
		writeError(w, http.StatusBadRequest, "bad_request", "session and a category/name profile are required")
		return SubagentRunsRequest{}, false
	}
	_, reference, inside := s.qualify(token, session)
	if !inside {
		writeError(w, http.StatusNotFound, "no_session", "that session does not exist on this server")
		return SubagentRunsRequest{}, false
	}
	may := s.may(token)
	if !may(reference + "/" + profile) {
		s.backendError(w, token, ErrUnknownTarget)
		return SubagentRunsRequest{}, false
	}
	return SubagentRunsRequest{Session: reference, Profile: profile, MayProfile: may, ExposeEphemeral: s.options().ExposeEphemeralRuns}, true
}

// subagentRunID reads the run id of a path segment; ok is false after the 400 was written.
func subagentRunID(w http.ResponseWriter, segment string) (string, bool) {
	id, err := url.PathUnescape(segment)
	if err != nil || !subagentRunIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "a sub-agent run id is sub_<8 hex digits> or rr_<16 hex digits>")
		return "", false
	}
	return id, true
}

// subagentRunsError answers what a backend refused; a refusal of its own is a 400 with its code.
func (s *Server) subagentRunsError(w http.ResponseWriter, token Token, err error) {
	var refusal *Refusal
	switch {
	case errors.Is(err, ErrNoRun):
		writeError(w, http.StatusNotFound, "no_run", "that profile has no such sub-agent run")
	case errors.Is(err, ErrEphemeralRunsHidden):
		s.options().Logger.Warn("remote api: ephemeral runs hidden", "token", token.ID)
		writeError(w, http.StatusForbidden, "ephemeral_runs_hidden", "this profile does not keep its sub-agent runs, and this server does not expose such runs to other servers (server.remote_api.expose_ephemeral_runs)")
	case errors.As(err, &refusal):
		writeError(w, http.StatusBadRequest, refusal.Code, refusal.Message)
	default:
		s.backendError(w, token, err)
	}
}

// handleSubagentRuns lists the sub-agent runs of a profile: GET subagent_runs?session&profile, for a
// token with the profile action. Only session and profile are read.
func (s *Server) handleSubagentRuns(w http.ResponseWriter, r *http.Request, token Token) {
	backend, ok := s.options().Backend.(SubagentRunsBackend)
	if !ok || !token.Allows(ActionProfile) {
		s.deny(w, token, ActionProfile, "subagent_runs")
		return
	}
	request, ok := s.subagentRunsTarget(w, r, token, nil)
	if !ok {
		return
	}
	list, err := backend.ListSubagentRuns(r.Context(), request)
	if err != nil {
		s.subagentRunsError(w, token, err)
		return
	}
	if list.Runs == nil {
		list.Runs = []SubagentRun{}
	}
	writeJSON(w, http.StatusOK, list)
}

// handleSubagentRun answers the summary of one run: GET subagent_runs/{id}?session&profile, for a
// token with the profile action.
func (s *Server) handleSubagentRun(w http.ResponseWriter, r *http.Request, token Token, segment string) {
	backend, ok := s.options().Backend.(SubagentRunsBackend)
	if !ok || !token.Allows(ActionProfile) {
		s.deny(w, token, ActionProfile, "subagent_runs")
		return
	}
	target, ok := s.subagentRunsTarget(w, r, token, nil)
	if !ok {
		return
	}
	id, ok := subagentRunID(w, segment)
	if !ok {
		return
	}
	output, err := backend.InspectSubagentRun(r.Context(), SubagentRunRequest{SubagentRunsRequest: target, ID: id})
	if err != nil {
		s.subagentRunsError(w, token, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": output})
}

// handleSubagentRunTranscript reads the transcript of one run: GET subagent_runs/{id}/transcript with
// session, profile and the profile_transcript selectors (source, part, search, turn_part, get_part,
// cursor), for a token with the transcripts action.
func (s *Server) handleSubagentRunTranscript(w http.ResponseWriter, r *http.Request, token Token, segment string) {
	backend, ok := s.options().Backend.(SubagentRunsBackend)
	if !ok || !token.Allows(ActionTranscripts) {
		s.deny(w, token, ActionTranscripts, "subagent_runs")
		return
	}
	keys := transcriptKeys["profile_transcript"]
	target, ok := s.subagentRunsTarget(w, r, token, keys)
	if !ok {
		return
	}
	id, ok := subagentRunID(w, segment)
	if !ok {
		return
	}
	arguments, ok := transcriptArguments(w, r, "profile_transcript", keys, map[string]bool{"session": true, "profile": true})
	if !ok {
		return
	}
	output, err := backend.SubagentRunTranscript(r.Context(), SubagentRunTranscriptRequest{
		SubagentRunRequest: SubagentRunRequest{SubagentRunsRequest: target, ID: id}, Arguments: arguments,
	})
	if err != nil {
		s.subagentRunsError(w, token, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": output})
}
