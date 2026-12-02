package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNormalizeVersion(t *testing.T) {
	for in, want := range map[string]string{
		"1.1.0":          "1.1.0",
		"1.1.0+previous": "1.1.0",
		"1.0-rc.1+build": "1.0-rc.1",
		"1.0-rc.1":       "1.0-rc.1",
		"":               "",
		"not a version!": "not a version!",
		"snapshot":       "snapshot",
		"1.0+bad+build":  "1.0+bad+build",
	} {
		if got := NormalizeVersion(in); got != want {
			t.Errorf("NormalizeVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClientRequestsTheNormalizedVersionDirectory(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()

	client := NewClient(server.URL)
	_, _ = client.GetModuleFile(context.Background(), "a", "1.1.0+previous")
	_, _ = client.GetSource(context.Background(), "a", "1.1.0+previous")
	want := []string{"/modules/a/1.1.0/MODULE.bazel", "/modules/a/1.1.0/source.json"}
	if fmt.Sprint(paths) != fmt.Sprint(want) {
		t.Fatalf("requested %v, want %v", paths, want)
	}
}
