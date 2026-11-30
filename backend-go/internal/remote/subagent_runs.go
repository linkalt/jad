package remote

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// SubagentRun is one sub-agent run a remote lists for a profile. Every string is the peer's,
// untrusted: a caller checks Status against the closed set before it shows or matches it.
type SubagentRun struct {
	ID          string     `json:"id"`
	RemoteRunID string     `json:"remote_run_id,omitempty"`
	Agent       string     `json:"agent"`
	Status      string     `json:"status"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	ResumedFrom string     `json:"resumed_from,omitempty"`
}

// SubagentRunList is the remote's sub-agent runs of a profile. Persisted is whether the profile
// keeps its runs on disk (they outlive a restart of the remote); EphemeralExposed whether the
// remote shows the runs of a profile that does not.
type SubagentRunList struct {
	Session          string        `json:"session"`
	Profile          string        `json:"profile"`
	Persisted        bool          `json:"persisted"`
	EphemeralExposed bool          `json:"ephemeral_exposed"`
	Runs             []SubagentRun `json:"runs"`
}

func subagentRunsQuery(session, profile string) url.Values {
	return url.Values{"session": {session}, "profile": {profile}}
}

// ListSubagentRuns asks the remote for the sub-agent runs of a profile (session in the remote's own
// <workspace>:<session> form). A remote older than this route answers 404 not_found. The read is
// retried.
func (c *Client) ListSubagentRuns(ctx context.Context, session, profile string, hops int) (SubagentRunList, error) {
	var list SubagentRunList
	path := apiPrefix + "subagent_runs?" + subagentRunsQuery(session, profile).Encode()
	if err := c.Do(ctx, Request{Method: http.MethodGet, Path: path, Hops: hops, Retry: true}, &list); err != nil {
		return SubagentRunList{}, err
	}
	return list, nil
}

// SubagentRunInfo asks the remote for the summary of one run of a profile: ids, agent, state and
// current input tokens, as rendered text. runID is the run's native id or a remote run id. The
// read is retried.
func (c *Client) SubagentRunInfo(ctx context.Context, session, profile, runID string, hops int) (string, error) {
	var answer struct {
		Output string `json:"output"`
	}
	path := apiPrefix + "subagent_runs/" + url.PathEscape(runID) + "?" + subagentRunsQuery(session, profile).Encode()
	if err := c.Do(ctx, Request{Method: http.MethodGet, Path: path, Hops: hops, Retry: true}, &answer); err != nil {
		return "", err
	}
	return answer.Output, nil
}

// SubagentRunTranscript asks the remote to run its profile_transcript on one run of a profile, with
// query as the tool's selectors (source, part, search, turn_part, get_part, cursor), and returns the
// rendered result. The read is retried.
func (c *Client) SubagentRunTranscript(ctx context.Context, session, profile, runID string, query url.Values, hops int) (string, error) {
	var answer struct {
		Output string `json:"output"`
	}
	values := subagentRunsQuery(session, profile)
	for key, list := range query {
		if key == "session" || key == "profile" {
			continue
		}
		for _, value := range list {
			values.Add(key, value)
		}
	}
	path := apiPrefix + "subagent_runs/" + url.PathEscape(runID) + "/transcript?" + values.Encode()
	if err := c.Do(ctx, Request{Method: http.MethodGet, Path: path, Hops: hops, Retry: true}, &answer); err != nil {
		return "", err
	}
	return answer.Output, nil
}
