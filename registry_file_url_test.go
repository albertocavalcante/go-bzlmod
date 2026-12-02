package gobzlmod

import (
	"context"
	"net/url"
	"path/filepath"
	"testing"
)

// A file:// registry URL's path is percent-decoded, as java.net.URI.getPath
// decodes it in Bazel, so a directory with a space is read.
func TestFileRegistryPathIsDecoded(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"my registry/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0"),
	})
	escaped := (&url.URL{Path: filepath.ToSlash(filepath.Join(dir, "my registry"))}).EscapedPath()

	list, err := Resolve(context.Background(), ContentSource(discoveryModule("root", "1.0")+discoveryDep("alpha", "1.0")),
		WithRegistries("file://"+escaped))
	if err != nil {
		t.Fatal(err)
	}
	if got := resolvedCoordinates(list); len(got) != 1 || got[0] != "alpha@1.0" {
		t.Fatalf("resolved %v, want [alpha@1.0]", got)
	}
}
