package gobzlmod

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/albertocavalcante/go-bzlmod/internal/urltext"
)

// validateRegistryURL refuses a registry URL Bazel cannot use, with Bazel's
// reasons (RegistryFactoryImpl.createRegistry, Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/RegistryFactoryImpl.java#L45):
// one without a scheme, with a scheme other than http, https or file, or a
// file URL that is not of the form file:///abs/path, since a relative or
// empty path would name the working directory. It also refuses a query or
// fragment: requests append their paths to the registry URL as text, as
// IndexRegistry.constructUrl does (Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/IndexRegistry.java#L134),
// so the path would end up in the query or fragment and every request would
// miss. Bazel fails there too, later; this says why before any request.
func validateRegistryURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return &RegistryURLError{URL: raw, Reason: "is not a valid URL"}
	case u.Scheme == "":
		return &RegistryURLError{URL: raw, Reason: "has no scheme -- supported schemes are: http://, https:// and file://"}
	case u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file":
		return &RegistryURLError{URL: raw, colon: true,
			Reason: "unrecognized registry URL protocol -- supported schemes are: http://, https:// and file://"}
	case u.Scheme == "file" && (u.Opaque != "" || u.Host != "" || u.Path == ""):
		return &RegistryURLError{URL: raw, Reason: "path is not valid -- did you mean to use file:///foo/bar or file:///c:/foo/bar for Windows?"}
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
