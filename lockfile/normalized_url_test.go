package lockfile

import "testing"

// The lockfile records the URL Bazel fetched, which is built from the
// normalized version.
func TestBuildModuleFileURLNormalizesTheVersion(t *testing.T) {
	got := buildModuleFileURL("https://bcr.bazel.build/", "a", "1.1.0+previous")
	want := "https://bcr.bazel.build/modules/a/1.1.0/MODULE.bazel"
	if got != want {
		t.Fatalf("buildModuleFileURL = %q, want %q", got, want)
	}
}
