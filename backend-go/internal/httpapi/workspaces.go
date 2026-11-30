package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"jad/backend-go/internal/sessionfs"
)

// WorkspaceInfo is one workspace of /api/workspaces (workspace layout only).
type WorkspaceInfo struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Directory string `json:"directory"`
	// Start marks the workspace the server was started in: the default of a catalog route
	// without a scope and of a library request without a workspace.
	Start bool `json:"start,omitempty"`
	// Unavailable says why a listed workspace is not served; empty when it is.
	Unavailable string `json:"unavailable,omitempty"`
}

// ErrWorkspacesUnavailable is a registration or reload on a resolver that cannot load the
// workspace layout again; the admin routes answer 501.
var ErrWorkspacesUnavailable = errors.New("the workspaces of this server cannot be loaded again")

// WorkspaceAdmin changes the workspaces while the server runs. A resolver that does not have it
// answers 501 to the two POST routes. Its errors are told apart with errors.Is:
// sessionfs.ErrInvalidWorkspace is 400, sessionfs.ErrWorkspaceConflict 409 and
// ErrWorkspacesUnavailable 501; any other error is a 500 whose text is not sent.
type WorkspaceAdmin interface {
	// RegisterWorkspace lists the workspace in global.json and serves it at once.
	RegisterWorkspace(ctx context.Context, id, path, label string) (WorkspaceInfo, error)
	// ReloadWorkspaces loads the layout files again and returns every known workspace.
	ReloadWorkspaces(ctx context.Context) ([]WorkspaceInfo, error)
}

// WorkspaceLister lists the workspaces; a resolver without it answers an empty list.
type WorkspaceLister interface {
	Workspaces(ctx context.Context) ([]WorkspaceInfo, error)
}

// handleWorkspaces serves the workspaces group, behind the token check and the cross-site
// check of the root table:
//   - GET /api/workspaces answers {"workspaces": [...]}: the workspaces of the workspace layout,
//     served ones and skipped ones; empty outside it.
//   - POST /api/workspaces registers {id, path, label?} and answers 201 {"workspace": {...}}.
//   - POST /api/workspaces/reload loads the layout again and answers 200 {"workspaces": [...]}.
//
// Any other path under /api/workspaces is 404.
func (h *Handler) handleWorkspaces(w http.ResponseWriter, r *http.Request, segments []string) {
	switch {
	case len(segments) == 2:
		switch r.Method {
		case http.MethodGet:
			h.handleWorkspaceList(w, r)
		case http.MethodPost:
			h.handleWorkspaceRegister(w, r)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeJSONError(w, &StatusError{Code: http.StatusMethodNotAllowed, Message: "the workspaces take GET and POST"})
		}
	case len(segments) == 3 && segments[2] == "reload":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, &StatusError{Code: http.StatusMethodNotAllowed, Message: "the workspace reload takes POST"})
			return
		}
		h.handleWorkspaceReload(w, r)
	default:
		writeJSONError(w, &StatusError{Code: http.StatusNotFound, Message: "not found"})
	}
}

func (h *Handler) handleWorkspaceList(w http.ResponseWriter, r *http.Request) {
	workspaces := []WorkspaceInfo{}
	if h.workspaces != nil {
		listed, err := h.workspaces.Workspaces(r.Context())
		if err != nil {
			writeJSONError(w, err)
			return
		}
		workspaces = append(workspaces, listed...)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string][]WorkspaceInfo{"workspaces": workspaces})
}

func (h *Handler) handleWorkspaceRegister(w http.ResponseWriter, r *http.Request) {
	if h.workspaceAdmin == nil {
		writeJSONError(w, workspaceAdminError(ErrWorkspacesUnavailable))
		return
	}
	raw, err := h.readWorkspaceBody(w, r)
	if err != nil {
		writeJSONError(w, err)
		return
	}
	var body struct {
		ID    string `json:"id"`
		Path  string `json:"path"`
		Label string `json:"label"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: `the body must be a JSON object such as {"id":"b","path":"/work/b","label":"B"}`})
		return
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: "the body must be one JSON object"})
		return
	}
	info, err := h.workspaceAdmin.RegisterWorkspace(r.Context(), body.ID, body.Path, body.Label)
	if err != nil {
		writeJSONError(w, workspaceAdminError(err))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]WorkspaceInfo{"workspace": info})
}

func (h *Handler) handleWorkspaceReload(w http.ResponseWriter, r *http.Request) {
	if h.workspaceAdmin == nil {
		writeJSONError(w, workspaceAdminError(ErrWorkspacesUnavailable))
		return
	}
	raw, err := h.readWorkspaceBody(w, r)
	if err != nil {
		writeJSONError(w, err)
		return
	}
	// The reload takes nothing: an empty body or an empty object.
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
		var body struct{}
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil || !errors.Is(tokenError(decoder), io.EOF) {
			writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: "the workspace reload takes no body, or {}"})
			return
		}
	}
	workspaces, err := h.workspaceAdmin.ReloadWorkspaces(r.Context())
	if err != nil {
		writeJSONError(w, workspaceAdminError(err))
		return
	}
	if workspaces == nil {
		workspaces = []WorkspaceInfo{}
	}
	writeJSON(w, http.StatusOK, map[string][]WorkspaceInfo{"workspaces": workspaces})
}

func tokenError(decoder *json.Decoder) error {
	_, err := decoder.Token()
	return err
}

// readWorkspaceBody reads the request body up to the body limit: 413 when it is larger, 400
// when it cannot be read.
func (h *Handler) readWorkspaceBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, &StatusError{Code: http.StatusRequestEntityTooLarge, Message: "request body is too large"}
		}
		return nil, &StatusError{Code: http.StatusBadRequest, Message: "request body could not be read"}
	}
	return raw, nil
}

// workspaceAdminError gives an error of WorkspaceAdmin its status. The kinds the admin can act
// on keep their text (it names the id, folder or file at fault); any other error is left as it
// is, a 500 whose text is not sent. The cause stays for errors.Is.
func workspaceAdminError(err error) error {
	switch {
	case errors.Is(err, ErrWorkspacesUnavailable):
		return &StatusError{Code: http.StatusNotImplemented, Message: "the workspaces of this server cannot be changed while it runs", Cause: err}
	case errors.Is(err, sessionfs.ErrInvalidWorkspace):
		return &StatusError{Code: http.StatusBadRequest, Message: err.Error(), Cause: err}
	case errors.Is(err, sessionfs.ErrWorkspaceConflict):
		return &StatusError{Code: http.StatusConflict, Message: err.Error(), Cause: err}
	}
	return err
}
