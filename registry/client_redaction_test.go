package registry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Client errors never show the registry URL's credentials or query.
func TestClientErrorsHideCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, base string
		transport  roundTripFunc
		want       string
	}{
		{
			name:      "request cannot be built",
			base:      "https://user:pa ss@registry.test/base",
			transport: func(*http.Request) (*http.Response, error) { panic("no request expected") },
			want:      `failed to fetch metadata for alpha: parse "https://<redacted>": net/url: invalid userinfo`,
		},
		{
			name:      "request fails",
			base:      "https://user:secret@registry.test/base",
			transport: func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") },
			want:      `failed to fetch metadata for alpha: Get "https://registry.test/base/modules/alpha/metadata.json": connection refused`,
		},
		{
			name: "status",
			base: "https://user:secret@registry.test/base",
			transport: func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			},
			want: "failed to fetch metadata for alpha: HTTP 404: https://registry.test/base/modules/alpha/metadata.json",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewClient(tc.base, WithHTTPClient(&http.Client{Transport: tc.transport}))
			_, err := c.GetMetadata(context.Background(), "alpha")
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}
