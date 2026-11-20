package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
)

// CatalogFileInfo identifies one catalog file and the version of its bytes.
type CatalogFileInfo struct {
	ID   string `json:"id"`
	ETag string `json:"etag,omitempty"`
	// Name is the display name the file sets; it is left out when unset.
	Name string `json:"name,omitempty"`
	// Sessions lists the sessions that can use a profile; it is set for profiles only.
	Sessions []CatalogSessionRef `json:"sessions,omitempty"`
	// Efforts are the reasoning efforts a model file lists; set for models only, left out when none.
	Efforts []string `json:"efforts,omitempty"`
	// Error is set on a file the listing could not read; the entry has no etag, and the etag is left out.
	Error string `json:"error,omitempty"`
}

// CatalogSessionRef names one session in a profile's listing.
type CatalogSessionRef struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// CatalogFile is one catalog file as stored.
type CatalogFile struct {
	CatalogFileInfo
	Data []byte
}

// CatalogFiles is an optional extension that lists, reads, writes and deletes the files of
// a configuration catalog (profiles). The kind is the URL word ("profiles"). Writes and
// deletes carry the HTTP preconditions; the extension checks them.
type CatalogFiles interface {
	// scope is the "scope" query parameter (global or workspace:<id>; empty is the
	// start workspace's profiles and the global shared catalogs).
	ListCatalogFiles(ctx context.Context, kind, scope string) ([]CatalogFileInfo, error)
	ReadCatalogFile(ctx context.Context, kind, id, scope string) (CatalogFile, error)
	WriteCatalogFile(ctx context.Context, kind, id, scope string, data []byte, ifMatch, ifNoneMatch string) (info CatalogFileInfo, created bool, err error)
	DeleteCatalogFile(ctx context.Context, kind, id, scope, ifMatch string) error
}

// flatCatalogKinds are the catalogs whose files are flat <name>.json, with no category level.
var flatCatalogKinds = map[string]bool{"sandbox": true, "cache": true}

// handleCatalogFiles serves /api/catalog/{kind}, /api/catalog/{kind}/{category}/{name} for the
// categorized kinds and /api/catalog/{kind}/{name} for the flat ones (flatCatalogKinds). The
// other shape of a kind is not found.
func (h *Handler) handleCatalogFiles(w http.ResponseWriter, r *http.Request, segments []string) {
	if len(segments) >= 3 && segments[2] == "sessions" {
		h.handleCatalogSessions(w, r, segments)
		return
	}
	if h.catalogFiles == nil {
		writeJSONError(w, &StatusError{Code: http.StatusNotImplemented, Message: "catalog files are unavailable"})
		return
	}
	if len(segments) < 3 || len(segments) > 5 {
		writeJSONError(w, &StatusError{Code: http.StatusNotFound, Message: "not found"})
		return
	}
	kind := segments[2]
	flat := flatCatalogKinds[kind]
	if (flat && len(segments) == 5) || (!flat && len(segments) == 4) {
		writeJSONError(w, &StatusError{Code: http.StatusNotFound, Message: "not found"})
		return
	}
	scope := r.URL.Query().Get("scope")
	if len(segments) == 3 {
		if r.Method != http.MethodGet {
			writeJSONError(w, &StatusError{Code: http.StatusMethodNotAllowed, Message: "method not allowed"})
			return
		}
		files, err := h.catalogFiles.ListCatalogFiles(r.Context(), kind, scope)
		if err != nil {
			writeJSONError(w, err)
			return
		}
		if files == nil {
			files = []CatalogFileInfo{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": files})
		return
	}
	id := segments[3]
	if !flat {
		id += "/" + segments[4]
	}
	switch r.Method {
	case http.MethodGet:
		file, err := h.catalogFiles.ReadCatalogFile(r.Context(), kind, id, scope)
		if err != nil {
			writeJSONError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("ETag", file.ETag)
		_, _ = w.Write(file.Data)
	case http.MethodPut:
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxBodyBytes))
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeJSONError(w, &StatusError{Code: http.StatusRequestEntityTooLarge, Message: "request body is too large"})
				return
			}
			writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: "request body could not be read"})
			return
		}
		info, created, err := h.catalogFiles.WriteCatalogFile(r.Context(), kind, id, scope, data, strings.TrimSpace(r.Header.Get("If-Match")), strings.TrimSpace(r.Header.Get("If-None-Match")))
		if err != nil {
			writeJSONError(w, err)
			return
		}
		w.Header().Set("ETag", info.ETag)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, info)
	case http.MethodDelete:
		if err := h.catalogFiles.DeleteCatalogFile(r.Context(), kind, id, scope, strings.TrimSpace(r.Header.Get("If-Match"))); err != nil {
			writeJSONError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, &StatusError{Code: http.StatusMethodNotAllowed, Message: "method not allowed"})
	}
}
