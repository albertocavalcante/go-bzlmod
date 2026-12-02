package gobzlmod

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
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
			name:       "request cannot be built",
			registries: []string{"https://user:pa ss@registry.test/base"},
			transport:  func(*http.Request) (*http.Response, error) { panic("no request expected") },
			want:       `build dependency graph: fetch alpha@1.0: parse "https://<redacted>": net/url: invalid userinfo`,
		},
		{
			name:       "scheme-less registry",
			registries: []string{"token@registry.test/base"},
			transport:  nil,
			want:       `build dependency graph: fetch alpha@1.0: Get "<redacted>": unsupported protocol scheme ""`,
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
			client := &http.Client{}
			if tc.transport != nil {
				client.Transport = &roundTripperFunc{fn: tc.transport}
			}
			_, err := Resolve(context.Background(), root, WithRegistries(tc.registries...), WithHTTPClient(client))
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

// Debug and warning logs show registry URLs and request errors the same way.
func TestRegistryLogsHideCredentials(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	failing := &http.Client{Transport: &roundTripperFunc{fn: func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	}}}
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0"))

	_, _ = Resolve(context.Background(), root, WithRegistries("http://user:secret@registry.test/base?token=abc"),
		WithHTTPClient(failing), WithRegistryTrace(), WithLogger(logger))
	_, _ = Resolve(context.Background(), root, WithRegistries("file://user:secret@/missing1", "file://user:secret@/missing2"),
		WithHTTPClient(failing), WithLogger(logger))

	for _, secret := range []string{"user", "secret", "token"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain %q:\n%s", secret, logs.String())
		}
	}
	// The request path follows the base URL's query, which Display drops.
	for _, want := range []string{"url=http://registry.test/base\n", `urls="[file:///missing1 file:///missing2]"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %s:\n%s", want, logs.String())
		}
	}
}
