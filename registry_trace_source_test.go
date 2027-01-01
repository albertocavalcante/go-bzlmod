package gobzlmod

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// cairo and gdk-pixbuf in the Bazel Central Registry write patch_strip as a
// string. A traced resolution reads source.json, so it must accept that.
func TestResolveWithTraceAcceptsPatchStripString(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/modules/a/1.0/MODULE.bazel":
			fmt.Fprint(w, `module(name = "a", version = "1.0")`)
		case "/modules/a/1.0/source.json":
			fmt.Fprint(w, `{"url":"https://example.com/a.tar.gz","integrity":"sha256-x","patch_strip":"1"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	result, err := Resolve(context.Background(),
		ContentSource(`bazel_dep(name = "a", version = "1.0")`),
		WithRegistries(server.URL), WithRegistryTrace())
	if err != nil {
		t.Fatal(err)
	}
	if module := result.Module("a"); module == nil || module.Source == nil {
		t.Fatalf("module a = %+v, want source information", module)
	}
}
