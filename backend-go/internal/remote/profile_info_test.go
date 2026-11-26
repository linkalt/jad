package remote

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

// ProfileInfo is one GET to the profile route with the session and the profile in the query. The
// client has no compaction or reset call, so none can reach the remote from here.
func TestClientProfileInfoIsOneReadOnlyGet(t *testing.T) {
	var method, path, query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte(`{"output":"profile dev/coder | context tokens: 7"}`))
	}))
	defer server.Close()
	client := newClient(t, httpEntry(t, server))
	output, err := client.ProfileInfo(context.Background(), "main", "dev/coder", 1)
	if err != nil || output != "profile dev/coder | context tokens: 7" {
		t.Fatalf("info: %q, %v", output, err)
	}
	if method != http.MethodGet || path != "/api/remote/v1/profile" {
		t.Fatalf("the remote saw %s %s; want one GET to the profile route", method, path)
	}
	values, _ := url.ParseQuery(query)
	if values.Get("session") != "main" || values.Get("profile") != "dev/coder" || len(values) != 2 {
		t.Fatalf("query = %q; want session and profile only", query)
	}
}

// ListProfiles is one GET to the profiles route with the session in the query; the statuses of a
// remote that reports them are decoded, and an older remote's answer has none.
func TestClientListProfilesIsOneReadOnlyGet(t *testing.T) {
	var method, path, query string
	var answer atomic.Value
	answer.Store(`{"session":"w:main","profiles":["dev/coder","review/a"],"statuses":{"dev/coder":"running"}}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte(answer.Load().(string)))
	}))
	defer server.Close()
	client := newClient(t, httpEntry(t, server))
	list, err := client.ListProfiles(context.Background(), "w:main", 1)
	if err != nil || list.Session != "w:main" || len(list.Profiles) != 2 || list.Profiles[1] != "review/a" || list.Statuses["dev/coder"] != "running" || len(list.Statuses) != 1 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if method != http.MethodGet || path != "/api/remote/v1/profiles" {
		t.Fatalf("the remote saw %s %s; want one GET to the profiles route", method, path)
	}
	if values, _ := url.ParseQuery(query); values.Get("session") != "w:main" || len(values) != 1 {
		t.Fatalf("query = %q; want the session only", query)
	}
	answer.Store(`{"session":"w:main","profiles":["dev/coder"]}`)
	older, err := client.ListProfiles(context.Background(), "w:main", 1)
	if err != nil || len(older.Profiles) != 1 || older.Statuses != nil {
		t.Fatalf("an older remote's list: %+v, %v", older, err)
	}
}
