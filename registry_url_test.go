package gobzlmod

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

const mustBeAbsolute = " must name an absolute path, as file:///foo/bar or file:///c:/foo/bar on Windows; " +
	"a host or an empty path would be read relative to the working directory"

const registryQueryHelp = " cannot carry a query or fragment: requests append their paths to the registry URL, " +
	"as Bazel does, so the path would end up in the query or fragment"

// A registry URL with a query or fragment is refused before any request:
// paths are appended to it as text, as in Bazel, so every request would
// miss (IndexRegistry.constructUrl, Bazel 9.3.3).
func TestRegistryURLWithQueryOrFragmentIsRefused(t *testing.T) {
	root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0")
	files := map[string]string{"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0")}
	for _, tc := range []struct {
		name, root string
		registries []string
		want       string
	}{
		{
			name: "query", root: root, registries: []string{"https://user:secret@registry.test/base?token=abc"},
			want: "invalid options: registry URL https://registry.test/base" + registryQueryHelp,
		},
		{
			name: "fragment", root: root, registries: []string{"http://registry.test", "https://registry.test/other#x"},
			want: "invalid options: registry URL https://registry.test/other" + registryQueryHelp,
		},
		{
			name: "empty query", root: root, registries: []string{"https://registry.test/base?"},
			want: "invalid options: registry URL https://registry.test/base" + registryQueryHelp,
		},
		{
			name: "override registry",
			root: root + `single_version_override(module_name = "alpha", registry = "https://registry.test/r?token=abc")` + "\n",
			want: "single_version_override of alpha: registry URL https://registry.test/r" + registryQueryHelp,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int64
			opts := []Option{WithHTTPClient(discoveryHTTPClient(files, &requests))}
			if tc.registries != nil {
				opts = append(opts, WithRegistries(tc.registries...))
			} else {
				opts = append(opts, WithRegistries("http://registry.test"))
			}
			_, err := Resolve(context.Background(), ContentSource(tc.root), opts...)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
			if requests.Load() != 0 {
				t.Fatalf("%d requests, want none", requests.Load())
			}
		})
	}

	for _, tc := range []struct{ raw, want string }{
		{"registry.test/base", "registry URL registry.test/base has no scheme -- supported schemes are: http://, https:// and file://"},
		{"token@registry.test/base", "registry URL <redacted> has no scheme -- supported schemes are: http://, https:// and file://"},
		{"ftp://registry.test/base", "registry URL ftp://registry.test/base: unrecognized registry URL protocol -- supported schemes are: http://, https:// and file://"},
		{"https://user:pa ss@registry.test/base", "registry URL https://<redacted> is not a valid URL"},
		{"file://", "registry URL file://" + mustBeAbsolute},
		{"file://rel/reg", "registry URL file://rel/reg" + mustBeAbsolute},
		{"file:rel/reg", "registry URL file:rel/reg path is not valid -- did you mean to use file:///foo/bar or file:///c:/foo/bar for Windows?"},
		{"file://C:/reg", "registry URL file://C:/reg" + mustBeAbsolute},
		// Bazel compares the scheme as written.
		{"HTTP://registry.test/base", "registry URL HTTP://registry.test/base: unrecognized registry URL protocol -- supported schemes are: http://, https:// and file://"},
		{"FILE:///abs/reg", "registry URL FILE:///abs/reg: unrecognized registry URL protocol -- supported schemes are: http://, https:// and file://"},
		{"Https://registry.test", "registry URL Https://registry.test: unrecognized registry URL protocol -- supported schemes are: http://, https:// and file://"},
		// The scheme stays as written when the rest is redacted.
		{"HTTP://user:secret@registry.test/base", "registry URL HTTP://registry.test/base: unrecognized registry URL protocol -- supported schemes are: http://, https:// and file://"},
		{"https://registry.test/a[b]", "registry URL https://registry.test/a[b] is not a valid URL"},
		{"https://registry.test/x?q=[1]", "registry URL https://registry.test/x is not a valid URL"},
		{"https://[::1]:8080/reg", ""},
		// java.net.URI refuses these characters; the value is shown as displayed.
		{"https://registry.test/a b", "registry URL https://registry.test/a%20b is not a valid URL"},
		{"https://registry.test/%zz", "registry URL https://registry.test/%zz is not a valid URL"},
		{"file:///reg?x=1", "registry URL file:///reg" + registryQueryHelp},
		{"file:///abs/reg", ""},
		{"file:///C:/reg", ""},
		{"http://registry.test", ""},
		{"https://user:token@registry.test/base/", ""},
	} {
		got := ""
		if err := validateRegistryURL(tc.raw); err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("validateRegistryURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	if _, err := NewRegistry([]string{"https://registry.test/base?token=abc"}); err == nil ||
		err.Error() != "registry URL https://registry.test/base"+registryQueryHelp {
		t.Errorf("NewRegistry: got %v", err)
	}
}

// The error is typed, also through an override's wrapping, and keeps the
// URL as given.
func TestRegistryURLErrorIsTyped(t *testing.T) {
	const registry = "https://user:secret@registry.test/r?token=abc"
	root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") +
		`single_version_override(module_name = "alpha", registry = "` + registry + `")` + "\n"
	_, err := Resolve(context.Background(), ContentSource(root), WithRegistries("http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(nil, nil)))
	var urlErr *RegistryURLError
	if !errors.As(err, &urlErr) || urlErr.URL != registry ||
		urlErr.Reason != "cannot carry a query or fragment: requests append their paths to the registry URL, "+
			"as Bazel does, so the path would end up in the query or fragment" {
		t.Fatalf("got %#v from %v", urlErr, err)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "token") {
		t.Errorf("message shows credentials: %v", err)
	}
}
