package gobzlmod

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Bazel 9.0.0 cannot load a root module with these overrides, so resolving one
// must fail before any registry request.
func TestResolveRejectsOverridesThatBazelRejects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected registry request %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	for name, test := range map[string]struct{ content, want string }{
		"duplicate": {
			content: `module(name = "root", version = "1.0")
bazel_dep(name = "a", version = "1.0")
single_version_override(module_name = "a", version = "1.0")
single_version_override(module_name = "a", version = "2.0")`,
			want: "multiple overrides for dep a found",
		},
		"duplicate of another kind": {
			content: `single_version_override(module_name = "a", version = "1.0")
local_path_override(module_name = "a", path = "a")`,
			want: "multiple overrides for dep a found",
		},
		"root module": {
			content: `module(name = "root", version = "1.0")
single_version_override(module_name = "root", version = "1.0")`,
			want: "invalid override for the root module found",
		},
		"one version": {
			content: `bazel_dep(name = "a", version = "1.0")
multiple_version_override(module_name = "a", versions = ["1.0"])`,
			want: "must specify at least 2 versions",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Resolve(context.Background(), ContentSource(test.content), WithRegistries(server.URL))
			var bad *BadModuleError
			if !errors.As(err, &bad) {
				t.Fatalf("Resolve() error = %v, want *BadModuleError", err)
			}
			if !strings.Contains(bad.Message, test.want) {
				t.Errorf("message = %q, want %q", bad.Message, test.want)
			}
		})
	}
}
