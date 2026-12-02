package gobzlmod

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (failingBody) Close() error             { return nil }

// Registry errors never show a registry URL's credentials, query or
// fragment, and say "fetch" once.
func TestRegistryErrorsHideCredentials(t *testing.T) {
	const registry = "http://user:secret@registry.test/base"
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0"))
	for _, tc := range []struct {
		name       string
		registries []string
		transport  func(*http.Request) (*http.Response, error)
		want       string
	}{
		{
			name:       "request fails",
			registries: []string{registry},
			transport:  func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") },
			want:       `build dependency graph: fetch alpha@1.0: Get "http://registry.test/base/modules/alpha/1.0/MODULE.bazel": connection refused`,
		},
		{
			name:       "body fails",
			registries: []string{registry},
			transport: func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: failingBody{}, Request: r}, nil
			},
			want: `build dependency graph: fetch alpha@1.0: read http://registry.test/base/modules/alpha/1.0/MODULE.bazel: connection reset`,
		},
		{
			name:       "not in any registry",
			registries: []string{registry, "https://other:token@mirror.test/r#frag"},
			transport: func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			},
			want: "build dependency graph: fetch alpha@1.0: module alpha not found in any registry: " +
				"http://registry.test/base: registry returned status 404 for module alpha@1.0\n" +
				"https://mirror.test/r: registry returned status 404 for module alpha@1.0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Resolve(context.Background(), root, WithRegistries(tc.registries...),
				WithHTTPClient(&http.Client{Transport: &roundTripperFunc{fn: tc.transport}}))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got error\n%v\nwant\n%s", err, tc.want)
			}
		})
	}
}

func TestRegistryErrorShowsURLWithoutCredentials(t *testing.T) {
	err := &RegistryError{StatusCode: http.StatusForbidden, URL: "https://user:secret@registry.test/bazel_registry.json?token=abc"}
	if got, want := err.Error(), "registry returned status 403 for https://registry.test/bazel_registry.json"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}
