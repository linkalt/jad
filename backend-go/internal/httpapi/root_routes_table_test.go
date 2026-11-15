package httpapi

import (
	"reflect"
	"testing"
)

func TestAuthenticatedRootRoutesAreTheClosedOrderedSet(t *testing.T) {
	segments := make([]string, 0, len(authenticatedRootRoutes))
	subpaths := make([]bool, 0, len(authenticatedRootRoutes))
	seen := map[string]bool{}
	for _, entry := range authenticatedRootRoutes {
		if seen[entry.segment] {
			t.Fatalf("segment %q is listed twice", entry.segment)
		}
		seen[entry.segment] = true
		segments = append(segments, entry.segment)
		subpaths = append(subpaths, entry.subpaths)
		if entry.serve == nil {
			t.Fatalf("entry %q has a nil serve", entry.segment)
		}
	}
	if want := []string{"library", "catalog", "workspaces", "server"}; !reflect.DeepEqual(segments, want) {
		t.Fatalf("segments = %v, want %v", segments, want)
	}
	if want := []bool{true, true, false, false}; !reflect.DeepEqual(subpaths, want) {
		t.Fatalf("subpaths = %v, want %v", subpaths, want)
	}
	for _, outside := range []string{"health", "sessions"} {
		if seen[outside] {
			t.Fatalf("%q must stay outside the authenticated root table", outside)
		}
	}
}

func TestEveryAuthenticatedRootRouteHasALoggableTemplate(t *testing.T) {
	examples := map[string]string{
		"library":    "/api/library",
		"catalog":    "/api/catalog/x",
		"workspaces": "/api/workspaces",
		"server":     "/api/server",
	}
	if len(examples) != len(authenticatedRootRoutes) {
		t.Fatalf("%d examples for %d table entries", len(examples), len(authenticatedRootRoutes))
	}
	for _, entry := range authenticatedRootRoutes {
		path, ok := examples[entry.segment]
		if !ok {
			t.Fatalf("no example path for table entry %q", entry.segment)
		}
		if got := routeTemplate(path); got == "unmatched" {
			t.Errorf("routeTemplate(%q) = %q for entry %q, want a route label", path, got, entry.segment)
		}
	}
	// The catalog group itself is two segments long and has no log label of its own.
	if got := routeTemplate("/api/catalog"); got != "unmatched" {
		t.Errorf("routeTemplate(%q) = %q, want unmatched", "/api/catalog", got)
	}
}
