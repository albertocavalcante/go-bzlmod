package gobzlmod

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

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
		{"file://", "registry URL file:// must name an absolute path, as file:///foo/bar or file:///c:/foo/bar on Windows"},

		{"file:rel/reg", "registry URL file:rel/reg path is not valid -- did you mean to use file:///foo/bar or file:///c:/foo/bar for Windows?"},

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

// A file URL's host is a UNC share on Windows, as java.net.URI and bz read
// it, and localhost is this machine everywhere.
func TestFileRegistryURLHosts(t *testing.T) {
	const notWindows = " a UNC share, which only Windows reads; write file:///foo/bar"
	for _, tc := range []struct {
		raw                string
		windows, unix      string // refusal reasons, empty when accepted
		windowsPath, uPath string
	}{
		{raw: "file://localhost/opt/reg", windowsPath: `\opt\reg`, uPath: "/opt/reg"},
		{raw: "file://server/share/reg", unix: `names host "server",` + notWindows, windowsPath: `\\server\share\reg`},
		{raw: "file://server/", windows: `names UNC host "server" without a share; write file://server/share/dir`, unix: `names host "server",` + notWindows},
		{raw: "file://C:/reg", windows: `names host "C", which looks like a drive letter; write file:///C:/path for a drive, or file://server/share/dir for a share`,
			unix: `names host "C",` + notWindows},
		{raw: "file://localhost", windows: "must name an absolute path, as file:///foo/bar or file:///c:/foo/bar on Windows",
			unix: "must name an absolute path, as file:///foo/bar or file:///c:/foo/bar on Windows"},
		{raw: "file:///opt/my%20reg", windowsPath: `\opt\my reg`, uPath: "/opt/my reg"},
		{raw: "file:///tmp/a%00b", windows: "is not a valid URL", unix: "is not a valid URL"},
		{raw: "file://localhost:80/opt/reg", windows: "names a port, which a file URL cannot have; write file:///foo/bar",
			unix: "names a port, which a file URL cannot have; write file:///foo/bar"},
		{raw: "file://LOCALHOST/opt/reg", windowsPath: `\opt\reg`, uPath: "/opt/reg"},
		// Only an ASCII letter looks like a drive.
		{raw: "file://~/reg", unix: `names host "~",` + notWindows},
	} {
		for _, platform := range []struct {
			windows bool
			want    string
		}{{true, tc.windows}, {false, tc.unix}} {
			got := ""
			if err := validateRegistryURLOn(tc.raw, platform.windows); err != nil {
				got = strings.TrimPrefix(err.Error(), "registry URL "+tc.raw+" ")
			}
			if got != platform.want {
				t.Errorf("validateRegistryURLOn(%q, windows=%v) = %q, want %q", tc.raw, platform.windows, got, platform.want)
			}
		}
		if tc.windowsPath != "" && runtime.GOOS == "windows" {
			if got := fileURLPathOn(tc.raw, true); got != tc.windowsPath {
				t.Errorf("fileURLPathOn(%q, windows) = %q, want %q", tc.raw, got, tc.windowsPath)
			}
		}
		if tc.uPath != "" && runtime.GOOS != "windows" {
			if got := fileURLPathOn(tc.raw, false); got != tc.uPath {
				t.Errorf("fileURLPathOn(%q, unix) = %q, want %q", tc.raw, got, tc.uPath)
			}
		}
	}
	// A UNC root is shown with two slashes, as it is written.
	if got := pathToFileURL(`\\server\share\reg`); got != "file://server/share/reg" {
		t.Errorf("pathToFileURL(UNC) = %q", got)
	}
	// The UNC conversion itself does not depend on the OS.
	if got := fileURLPathOn("file://server/share/a/../reg", true); got != `\\server\share\reg` {
		t.Errorf("UNC path = %q", got)
	}
	// What this platform accepts is what validateRegistryURL accepts.
	for _, raw := range []string{"file://server/share/reg", "file://localhost/opt/reg"} {
		if (validateRegistryURL(raw) == nil) != (validateRegistryURLOn(raw, runtime.GOOS == "windows") == nil) {
			t.Errorf("validateRegistryURL(%q) disagrees with this platform's rules", raw)
		}
	}
}
