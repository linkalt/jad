package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/session"
)

type fakeMaintenanceResolver struct {
	*fakeResolver
	mutation SessionMutation
	calls    [][2]string
	// activeRun reports a run of the profile the reset must be refused for.
	activeRun func(reference, profile string) bool
}

// maintenanceFake returns the fake, so a test resolver that embeds it is wired the same way.
func (r *fakeMaintenanceResolver) maintenanceFake() *fakeMaintenanceResolver { return r }

// ResetProfile is the port the reset route calls. The refusals are the app resolver's (see
// app/profile_reset.go and its tests); this fake answers the same status and text for a run
// the test holds, so the route's error mapping is what these tests check.
func (r *fakeMaintenanceResolver) ResetProfile(ctx context.Context, reference, profile string) error {
	resolved, err := r.ResolveMaintenance(ctx, reference, profile)
	if err != nil {
		return err
	}
	if r.activeRun != nil && r.activeRun(resolved.Reference, resolved.Profile) {
		return &StatusError{Code: http.StatusConflict, Message: "cannot reset a profile while a run is active"}
	}
	return resolved.Session.Reset(ctx)
}

func (r *fakeMaintenanceResolver) ResolveMaintenance(_ context.Context, reference, profile string) (ResolvedMutation, error) {
	r.calls = append(r.calls, [2]string{reference, profile})
	return ResolvedMutation{Reference: r.resolved.Reference, Profile: r.resolved.Profile, Session: r.mutation}, nil
}

type fakeMutation struct {
	compacted      bool
	reset          bool
	frontCompacted bool
	frontMessageID string
}

func (m *fakeMutation) Compact(context.Context) (CompactionResponse, error) {
	m.compacted = true
	return CompactionResponse{Compacted: true, CompactedItems: 6, RetainedItems: 2, Usage: json.RawMessage(`{"completed_responses":1}`)}, nil
}

func (m *fakeMutation) Reset(context.Context) error {
	m.reset = true
	return nil
}

func (m *fakeMutation) FrontCompact(_ context.Context, messageID string) (FrontCompactionResponse, error) {
	m.frontCompacted = true
	m.frontMessageID = messageID
	return FrontCompactionResponse{DeleteMode: "recoverable", ArchiveName: "messages-test.jsonl"}, nil
}

func TestCompactAndResetRoutesUseResolvedProfileAndFrontendPayloads(t *testing.T) {
	resolver := &fakeMaintenanceResolver{
		fakeResolver: &fakeResolver{resolved: ResolvedSession{Reference: "canonical", Profile: "dev", Runner: runnerFunc(func(context.Context, json.RawMessage, session.RunOptions) (session.RunResult, error) {
			return session.RunResult{}, nil
		})}},
		mutation: &fakeMutation{},
	}
	handler := testHandler(t, resolver, Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute})
	defer handler.Close()

	request := httptest.NewRequest(http.MethodPost, "/api/sessions/session-1/compact?profile=dev", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated compact status = %d, want 401", response.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/sessions/session-1/compact?profile=dev", nil)
	request.Header.Set("Authorization", "Bearer "+testAPIToken)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("compact status = %d, body=%s", response.Code, response.Body.String())
	}
	var compact struct {
		Compaction struct {
			Compacted      bool `json:"compacted"`
			CompactedItems int  `json:"compacted_items"`
			RetainedItems  int  `json:"retained_items"`
		} `json:"compaction"`
		Usage map[string]int `json:"usage"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &compact); err != nil {
		t.Fatal(err)
	}
	if !compact.Compaction.Compacted || compact.Compaction.CompactedItems != 6 || compact.Compaction.RetainedItems != 2 || compact.Usage["completed_responses"] != 1 {
		t.Fatalf("unexpected compact response: %+v", compact)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/sessions/session-1/reset?profile=dev", nil)
	request.Header.Set("Authorization", "Bearer "+testAPIToken)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "{\"reset\":true}\n" {
		t.Fatalf("reset response = %d %s", response.Code, response.Body.String())
	}
	mutation := resolver.mutation.(*fakeMutation)
	if !mutation.compacted || !mutation.reset {
		t.Fatalf("mutation calls: compact=%t reset=%t", mutation.compacted, mutation.reset)
	}
	if len(resolver.calls) != 2 || resolver.calls[0] != [2]string{"session-1", "dev"} || resolver.calls[1] != [2]string{"session-1", "dev"} {
		t.Fatalf("maintenance resolution calls = %#v", resolver.calls)
	}
}

// The retired statecontext route is an unknown route: it answers like any other unknown
// session path and resolves or mutates nothing, while compact on the same session works.
func TestRetiredStateContextRouteIsAnUnknownRoute(t *testing.T) {
	mutation := &fakeMutation{}
	resolver := &fakeMaintenanceResolver{
		fakeResolver: &fakeResolver{resolved: ResolvedSession{Reference: "canonical", Profile: "dev"}},
		mutation:     mutation,
	}
	handler := testHandler(t, resolver, Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute})
	defer handler.Close()
	post := func(path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+testAPIToken)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	unknown := post("/api/sessions/session-1/no-such-route?profile=dev", `{"prompt":"p"}`)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown route status = %d %s, want 404", unknown.Code, unknown.Body.String())
	}
	retired := post("/api/sessions/session-1/statecontext?profile=dev", `{"prompt":"p","preview":true}`)
	if retired.Code != unknown.Code || retired.Body.String() != unknown.Body.String() {
		t.Fatalf("retired route = %d %s, want the unknown-route answer %d %s", retired.Code, retired.Body.String(), unknown.Code, unknown.Body.String())
	}
	if len(resolver.calls) != 0 || mutation.compacted || mutation.reset || mutation.frontCompacted {
		t.Fatalf("retired route resolved or mutated: calls=%v mutation=%+v", resolver.calls, *mutation)
	}
	if control := post("/api/sessions/session-1/compact?profile=dev", `{}`); control.Code != http.StatusOK || !mutation.compacted {
		t.Fatalf("compact control = %d %s compacted=%t", control.Code, control.Body.String(), mutation.compacted)
	}
	if len(resolver.calls) != 1 || resolver.calls[0] != [2]string{"session-1", "dev"} {
		t.Fatalf("maintenance resolution calls = %#v", resolver.calls)
	}
}
