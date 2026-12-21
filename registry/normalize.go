package registry

import (
	"strings"

	"github.com/albertocavalcante/go-bzlmod/selection/version"
)

// NormalizeVersion returns the form of v that registry file locations are built
// from: the release and prerelease without build metadata. Bazel's
// IndexRegistry builds every file URL from Version.toString(), which is this
// normalized form, so "1.1.0+previous" is read from modules/<name>/1.1.0.
// A string that is not a Bazel version is returned unchanged.
func NormalizeVersion(v string) string {
	// Without build metadata, both valid and invalid inputs are returned unchanged.
	if !strings.Contains(v, "+") {
		return v
	}
	parsed, err := version.Parse(v)
	if err != nil || parsed.IsEmpty {
		return v
	}
	return parsed.Normalized
}
