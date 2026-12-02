package gobzlmod

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/albertocavalcante/go-bzlmod/internal/urltext"
)

// validateRegistryURL refuses a registry URL that cannot work, before any
// request. Bazel's RegistryFactoryImpl.createRegistry (Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/RegistryFactoryImpl.java#L45)
// refuses a value java.net.URI cannot parse, one without a scheme, a scheme
// other than exactly http, https or file (case-sensitive), and an opaque
// file:foo; those reasons use its wording. This check is stricter than
// Bazel for a file URL with a host or an empty path (file://rel/reg,
// file://), which go-bzlmod would read relative to the working directory.
// It also refuses a query or fragment: requests append their paths to the
// registry URL as text, as IndexRegistry.constructUrl does (Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/IndexRegistry.java#L134),
// so the path would end up in the query or fragment and every request would
// miss. Bazel fails there too, at the request; this says why up front.
func validateRegistryURL(raw string) error {
	const fileScheme = "file"
	const schemes = " -- supported schemes are: http://, https:// and file://"
	u, err := url.Parse(raw)
	switch {
	case err != nil || strings.ContainsAny(raw, " \"<>\\^`{|}"):
		// java.net.URI refuses these characters too.
		return &RegistryURLError{URL: raw, Reason: "is not a valid URL"}
	case u.Scheme == "":
		return &RegistryURLError{URL: raw, Reason: "has no scheme" + schemes}
	}
	// url.Parse lowercases the scheme; Bazel compares it as written.
	switch scheme := raw[:len(u.Scheme)]; {
	case scheme != "http" && scheme != "https" && scheme != fileScheme:
		return &RegistryURLError{URL: raw, colon: true, Reason: "unrecognized registry URL protocol" + schemes}
	case scheme == fileScheme && u.Opaque != "":
		return &RegistryURLError{URL: raw, Reason: "path is not valid -- did you mean to use file:///foo/bar or file:///c:/foo/bar for Windows?"}
	case scheme == fileScheme && (u.Host != "" || u.Path == ""):
		return &RegistryURLError{URL: raw, Reason: "must name an absolute path, as file:///foo/bar or file:///c:/foo/bar on Windows; " +
			"a host or an empty path would be read relative to the working directory"}
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#"):
		return &RegistryURLError{URL: raw, Reason: "cannot carry a query or fragment: requests append their paths to the registry URL, " +
			"as Bazel does, so the path would end up in the query or fragment"}
	}
	return nil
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
	return "registry URL " + urltext.Display(e.URL) + sep + e.Reason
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
