package remoteapi

import (
	"regexp"
	"slices"
	"strings"
)

// A token row reaches one workspace (Token.Workspace). The server limits
// each request to it before any backend is asked, so the Backend stays as it was: it is given
// the session with its workspace (<workspace>:<session>, or local:<workspace>/<session> in a
// transcript path), which it already resolves to one root. A request that names another
// workspace, a workspace the server does not serve and a session that does not exist all answer
// as a missing session.

var bareSessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// qualify turns a session as written in a request into its bare id (what the row's globs are
// matched against) and the reference the backend is given. ok is false when the session is not in the row's workspace.
func (s *Server) qualify(token Token, session string) (bare, reference string, ok bool) {
	if !slices.Contains(s.workspaces(), token.Workspace) {
		return "", "", false
	}
	if workspace, rest, qualified := strings.Cut(session, ":"); qualified {
		if workspace != token.Workspace {
			return "", "", false
		}
		session = rest
	}
	if !bareSessionPattern.MatchString(session) {
		return "", "", false
	}
	return session, token.Workspace + ":" + session, true
}

// may returns the token's profile check over the names the backend uses for a session,
// which are canonical references: <workspace>:<session> on a server of several workspaces and the
// bare id on one workspace alone. A row reaches a name only inside its workspace, and matches its globs on the bare session; a bare name is the row's only when the
// server has no other workspace.
func (s *Server) may(token Token) func(string) bool {
	return func(target string) bool {
		session, rest, found := strings.Cut(target, "/")
		if !found {
			return false
		}
		if workspace, bare, qualified := strings.Cut(session, ":"); qualified {
			if workspace != token.Workspace {
				return false
			}
			session = bare
		} else if workspaces := s.workspaces(); len(workspaces) != 1 || workspaces[0] != token.Workspace {
			return false
		}
		return token.MayProfile(session + "/" + rest)
	}
}

// qualifyPath makes the workspace of a transcript path the token's and checks that the session is
// in it: local:<workspace>/<session>[/<category>/<name>], <session>/<category>/<name>,
// <workspace>/<session>/<category>/<name>, subagent:<session>/<category>/<name>/<run id> and
// subagent:<workspace>/<session>/<category>/<name>/<run id> become
// local:<token workspace>/<session>[/<category>/<name>] or
// subagent:<token workspace>/<session>/<category>/<name>/<run id>. A path of any other shape is
// left for the backend to refuse. ok is false when the path names a session of another workspace.
func (s *Server) qualifyPath(token Token, path string) (string, bool) {
	prefix, body := "local:", path
	qualified := false
	if rest, found := strings.CutPrefix(path, "subagent:"); found {
		prefix, body = "subagent:", rest
	} else if rest, found := strings.CutPrefix(path, "local:"); found {
		body, qualified = rest, true
	}
	parts := strings.Split(body, "/")
	// sessionParts is how many leading segments write the session: <workspace>/<session> or
	// <session> alone.
	sessionParts := 0
	switch {
	case prefix == "subagent:" && len(parts) == 5, qualified && (len(parts) == 2 || len(parts) == 4), !qualified && prefix == "local:" && len(parts) == 4:
		sessionParts = 2
	case prefix == "subagent:" && len(parts) == 4, !qualified && prefix == "local:" && len(parts) == 3:
		sessionParts = 1
	default:
		return path, true
	}
	for _, part := range parts[:sessionParts] {
		if part == "" || strings.Contains(part, ":") {
			return path, true
		}
	}
	bare, _, ok := s.qualify(token, strings.Join(parts[:sessionParts], ":"))
	if !ok {
		return "", false
	}
	return prefix + strings.Join(append([]string{token.Workspace, bare}, parts[sessionParts:]...), "/"), true
}

// workspaces are the ids of the workspaces the server serves now (Options.WorkspaceIDs), else
// the ones it was given.
func (s *Server) workspaces() []string {
	opts := s.options()
	if opts.WorkspaceIDs != nil {
		return opts.WorkspaceIDs()
	}
	return opts.Workspaces
}
