package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jad/backend-go/internal/contentlibrary"
)

// kindTestID is a well-formed asset identifier (64 lower-case hex digits).
const kindTestID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// recordingLibrary is a RootLibrary stub that records every Read and answers "not found".
type recordingLibrary struct {
	reads []recordedRead
}

type recordedRead struct {
	kind      contentlibrary.Kind
	id        string
	workspace string
}

func (l *recordingLibrary) List(context.Context, string) (contentlibrary.Catalog, error) {
	return contentlibrary.Catalog{}, nil
}

func (l *recordingLibrary) Read(_ context.Context, kind contentlibrary.Kind, id, workspace string) (contentlibrary.Asset, bool, error) {
	l.reads = append(l.reads, recordedRead{kind: kind, id: id, workspace: workspace})
	return contentlibrary.Asset{}, false, nil
}

func newKindTestHandler(t *testing.T, library RootLibrary) *Handler {
	t.Helper()
	config := Config{
		APIToken:            testAPIToken,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
		SnapshotTurns:       24,
		MaxPageTurns:        50,
		MaxInlinePartBytes:  16 * 1024,
		ShutdownTimeout:     50 * time.Millisecond,
	}
	var (
		handler *Handler
		err     error
	)
	if library == nil {
		handler, err = NewHandler(config, &fakeResolver{})
	} else {
		handler, err = NewHandlerWithRootLibrary(config, &fakeResolver{}, library)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handler.Close)
	return handler
}

func kindTestGet(handler *Handler, path string, authorized bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if authorized {
		request.Header.Set("Authorization", "Bearer "+testAPIToken)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// The expected status, headers and bodies below were captured from the code before the kind table
// replaced the four-name comparison in handleRootLibrary.
func TestRootLibraryUnknownKindIsNotFoundWithoutReading(t *testing.T) {
	for _, kind := range []string{"", "Prompt", "prompts", "mcp", "resource"} {
		t.Run("kind="+kind, func(t *testing.T) {
			library := &recordingLibrary{}
			handler := newKindTestHandler(t, library)
			response := kindTestGet(handler, "/api/library/"+kind+"/"+kindTestID, true)

			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body %q", response.Code, response.Body.String())
			}
			if body := response.Body.String(); body != "{\"error\":\"not found\"}\n" {
				t.Fatalf("body = %q", body)
			}
			if got := response.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
				t.Fatalf("Content-Type = %q", got)
			}
			if got := response.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q", got)
			}
			if got := response.Header().Get("WWW-Authenticate"); got != "" {
				t.Fatalf("WWW-Authenticate = %q, want none", got)
			}
			if len(library.reads) != 0 {
				t.Fatalf("Read called for unknown kind %q: %+v", kind, library.reads)
			}
		})
	}
}

func TestRootLibraryKnownKindReadsOnceAndMissingItemIsNotFound(t *testing.T) {
	for _, kind := range []contentlibrary.Kind{"prompt", "template", "skill", "command"} {
		t.Run(string(kind), func(t *testing.T) {
			library := &recordingLibrary{}
			handler := newKindTestHandler(t, library)
			response := kindTestGet(handler, "/api/library/"+string(kind)+"/"+kindTestID+"?workspace=w", true)

			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body %q", response.Code, response.Body.String())
			}
			if body := response.Body.String(); body != "{\"error\":\"library item not found\"}\n" {
				t.Fatalf("body = %q", body)
			}
			if got := response.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q", got)
			}
			want := []recordedRead{{kind: kind, id: kindTestID, workspace: "w"}}
			if len(library.reads) != 1 || library.reads[0] != want[0] {
				t.Fatalf("reads = %+v, want %+v", library.reads, want)
			}
		})
	}
}

func TestRootLibraryUnknownKindWithoutTokenIsUnauthorizedFirst(t *testing.T) {
	for _, kind := range []string{"mcp", "Prompt", "prompt"} {
		library := &recordingLibrary{}
		handler := newKindTestHandler(t, library)
		response := kindTestGet(handler, "/api/library/"+kind+"/"+kindTestID, false)

		if response.Code != http.StatusUnauthorized {
			t.Fatalf("kind %q: status = %d, want 401", kind, response.Code)
		}
		if body := response.Body.String(); body != "{\"error\":\"API token required\"}\n" {
			t.Fatalf("kind %q: body = %q", kind, body)
		}
		if got := response.Header().Get("WWW-Authenticate"); got != `Bearer realm="jad"` {
			t.Fatalf("kind %q: WWW-Authenticate = %q", kind, got)
		}
		if len(library.reads) != 0 {
			t.Fatalf("kind %q: Read called without a token: %+v", kind, library.reads)
		}
	}
}

func TestRootLibraryUnavailableIsNotImplementedBeforeTheKindCheck(t *testing.T) {
	handler := newKindTestHandler(t, nil)
	for _, kind := range []string{"prompt", "mcp"} {
		response := kindTestGet(handler, "/api/library/"+kind+"/"+kindTestID, true)

		if response.Code != http.StatusNotImplemented {
			t.Fatalf("kind %q: status = %d, want 501", kind, response.Code)
		}
		if body := response.Body.String(); body != "{\"error\":\"root library is unavailable\"}\n" {
			t.Fatalf("kind %q: body = %q", kind, body)
		}
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("kind %q: Cache-Control = %q", kind, got)
		}
	}
}
