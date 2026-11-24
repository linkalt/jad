package remote

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// ListSubagents is one GET to the subagents route with the session and the profile in the query.
func TestClientListSubagentsIsOneReadOnlyGet(t *testing.T) {
	var method, path, query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query = r.Method, r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte(`{"output":"explore: Finds facts."}`))
	}))
	defer server.Close()
	client := newClient(t, httpEntry(t, server))
	output, err := client.ListSubagents(context.Background(), "main", "dev/coder", 1)
	if err != nil || output != "explore: Finds facts." {
		t.Fatalf("list: %q, %v", output, err)
	}
	if method != http.MethodGet || path != "/api/remote/v1/subagents" {
		t.Fatalf("the remote saw %s %s; want one GET to the subagents route", method, path)
	}
	values, _ := url.ParseQuery(query)
	if values.Get("session") != "main" || values.Get("profile") != "dev/coder" || len(values) != 2 {
		t.Fatalf("query = %q; want session and profile only", query)
	}
}
