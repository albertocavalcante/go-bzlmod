package gobzlmod

import (
	"fmt"
	"net/url"
	"runtime"
	"strings"

	"github.com/albertocavalcante/go-bzlmod/internal/urltext"
)

// validateRegistryURL refuses a registry URL that cannot work, before any
// request. Bazel's RegistryFactoryImpl.createRegistry (Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/RegistryFactoryImpl.java#L45)
// refuses a value java.net.URI cannot parse, one without a scheme, a scheme
// other than exactly http, https or file (case-sensitive), and an opaque
// file:foo; those reasons use its wording. A file URL's host is a UNC share
// on Windows (file://server/share/dir is \\server\share\dir) and localhost,
// in any case, is this machine, as Bazel reads registry files (HttpConnector,
// through java.net.URL's file handler) and as bz does. This check is stricter
// than Bazel for an empty path, a host without a share, a host other than
// localhost elsewhere, a port, and a NUL in the decoded path, which name no
// directory.
// It also refuses a query or fragment: requests append their paths to the
// registry URL as text, as IndexRegistry.constructUrl does (Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/IndexRegistry.java#L134),
// so the path would end up in the query or fragment and every request would
// miss. Bazel fails there too, at the request; this says why up front.
func validateRegistryURL(raw string) error {
	return validateRegistryURLOn(raw, isWindows)
}

// validateRegistryURLOn is validateRegistryURL for a given platform, so the
// Windows rules are testable anywhere.
func validateRegistryURLOn(raw string, windows bool) error {
	const fileScheme = "file"
	const schemes = " -- supported schemes are: http://, https:// and file://"
	u, err := url.Parse(raw)
	switch {
	case err != nil || strings.ContainsAny(raw, " \"<>\\^`{|}") || bracketOutsideHost(u):
		// java.net.URI refuses these characters too.
		return &RegistryURLError{URL: raw, Reason: "is not a valid URL"}
	case u.Scheme == "":
		return &RegistryURLError{URL: raw, Reason: "has no scheme" + schemes}
	}
	// url.Parse lowercases the scheme; Bazel compares it as written.
	switch scheme := raw[:len(u.Scheme)]; {
	case scheme != "http" && scheme != "https" && scheme != fileScheme:
		return &RegistryURLError{URL: raw, colon: true, Reason: "unrecognized registry URL protocol" + schemes}
	case (scheme == "http" || scheme == "https") && (u.Opaque != "" || u.Hostname() == ""):
		return &RegistryURLError{URL: raw, Reason: "must name a host"}
	case scheme == fileScheme && u.Opaque != "":
		return &RegistryURLError{URL: raw, Reason: "path is not valid -- did you mean to use file:///foo/bar or file:///c:/foo/bar for Windows?"}
	case scheme == fileScheme && fileURLProblem(u, windows) != "":
		return &RegistryURLError{URL: raw, Reason: fileURLProblem(u, windows)}
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#"):
		return &RegistryURLError{URL: raw, Reason: "cannot carry a query or fragment: requests append their paths to the registry URL, " +
			"as Bazel does, so the path would end up in the query or fragment"}
	}
	return nil
}

// fileURLProblem says why a file URL names no directory on this platform.
func fileURLProblem(u *url.URL, windows bool) string {
	switch host := fileURLHost(u); {
	case strings.ContainsRune(u.Path, 0):
		return "is not a valid URL"
	case u.Port() != "":
		return "names a port, which a file URL cannot have; write file:///foo/bar"
	case host != "" && !windows:
		return fmt.Sprintf("names host %q, a UNC share, which only Windows reads; write file:///foo/bar", host)
	case len(host) == 1 && isWindowsDriveLetter(host[0]):
		return fmt.Sprintf("names host %q, which looks like a drive letter; write file:///%s:/path for a drive, or file://server/share/dir for a share", host, host)
	case host != "" && (u.Path == "" || u.Path == "/"):
		return fmt.Sprintf("names UNC host %q without a share; write file://server/share/dir", host)
	case host == "" && u.Path == "":
		return "must name an absolute path, as file:///foo/bar or file:///c:/foo/bar on Windows"
	}
	return ""
}

// isWindows selects the platform's file URL rules.
var isWindows = runtime.GOOS == "windows"

// fileURLHost is a file URL's host, empty for none or localhost.
func fileURLHost(u *url.URL) string {
	if host := u.Hostname(); !strings.EqualFold(host, "localhost") {
		return host
	}
	return ""
}

// RegistryURLError reports a registry URL that cannot be used, found before
// any request. URL is the value as given, credentials included; Error shows
// it without credentials, query or fragment. Reason says what is wrong.
type RegistryURLError struct {
	URL    string
	Reason string
	colon  bool // Bazel's wording for an unknown scheme reads "URL: reason"
}

func (e *RegistryURLError) Error() string {
	sep := " "
	if e.colon {
		sep = ": "
	}
	return "registry URL " + shownRegistryURL(e.URL) + sep + e.Reason
}

// shownRegistryURL is the URL as written when it has nothing to hide (no
// userinfo, query, fragment or non-printable byte), and otherwise as
// urltext.Display shows it, with the scheme still as written: url.Parse
// lowercases it, and the reason may be about that very scheme.
func shownRegistryURL(raw string) string {
	shown := urltext.Display(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return shown
	}
	printable := strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r >= 0x7f }) < 0
	if u.User == nil && u.RawQuery == "" && !u.ForceQuery && !strings.Contains(raw, "#") && printable {
		return raw
	}
	if scheme := raw[:len(u.Scheme)]; strings.HasPrefix(shown, u.Scheme+":") {
		return scheme + shown[len(u.Scheme):]
	}
	return shown
}

// bracketOutsideHost reports '[' or ']' anywhere but an IPv6 host literal,
// where java.net.URI refuses them.
func bracketOutsideHost(u *url.URL) bool {
	rest := u.Opaque + u.RawPath + u.RawQuery + u.RawFragment
	if u.User != nil {
		rest += u.User.String()
	}
	return strings.ContainsAny(rest, "[]")
}

// validateOverrideRegistries checks the registry URLs the root module's
// overrides name.
func validateOverrideRegistries(overrides []Override) error {
	for _, o := range overrides {
		if o.Registry == "" {
			continue
		}
		if err := validateRegistryURL(o.Registry); err != nil {
			return fmt.Errorf("%s_override of %s: %w", o.Type, o.ModuleName, err)
		}
	}
	return nil
}
