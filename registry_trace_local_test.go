package gobzlmod

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A file:// registry's MODULE.bazel and source.json reads are traced like an
// HTTP registry's, keyed by the registry URL as configured, as Bazel's
// IndexRegistry.constructUrl keys them, with nil for a file probed and not
// found. ToLockfile leaves them out, as Bazel keeps file:// registry hashes
// out of its lockfile (BazelLockFileModule, Bazel 9.3.3).
func TestFileRegistryReadsAreTraced(t *testing.T) {
	const source = `{"url": "https://example.com/archive.tar.gz"}`
	dir := t.TempDir()
	local := map[string]string{
		"modules/b/1.0/MODULE.bazel": discoveryModule("b", "1.0"),
		"modules/b/1.0/source.json":  source,
	}
	for path, content := range local {
		path = filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	remote := map[string]string{
		"/modules/a/1.0/MODULE.bazel": discoveryModule("a", "1.0") + discoveryDep("b", "1.0"),
		"/modules/a/1.0/source.json":  source,
	}
	localURL := pathToFileURL(dir)
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("a", "1.0"))

	// The trailing slash is not doubled, as constructUrl does not double it.
	list, err := Resolve(context.Background(), root, WithRegistries(localURL+"/", "http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(remote, nil)), WithRegistryTrace())
	if err != nil {
		t.Fatal(err)
	}

	hash := func(content string) *string { h := sha256HexBytes([]byte(content)); return &h }
	want := map[string]*string{
		localURL + "/modules/a/1.0/MODULE.bazel":          nil,
		localURL + "/modules/b/1.0/MODULE.bazel":          hash(local["modules/b/1.0/MODULE.bazel"]),
		localURL + "/modules/b/1.0/source.json":           hash(source),
		"http://registry.test/modules/a/1.0/MODULE.bazel": hash(remote["/modules/a/1.0/MODULE.bazel"]),
		"http://registry.test/modules/a/1.0/source.json":  hash(source),
	}
	got := make(map[string]*string)
	for url, h := range list.RegistryFileHashes {
		if !strings.HasSuffix(url, "/bazel_registry.json") {
			got[url] = h
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RegistryFileHashes = %s, want %s", formatHashes(got), formatHashes(want))
	}

	for url := range list.ToLockfile().RegistryFileHashes {
		if strings.HasPrefix(url, "file:") {
			t.Errorf("ToLockfile kept %s; Bazel's lockfile has no file:// registry entries", url)
		}
	}
	if lf := list.ToLockfile(); lf.RegistryFileHashes["http://registry.test/modules/a/1.0/MODULE.bazel"] == nil {
		t.Errorf("ToLockfile dropped the HTTP registry's MODULE.bazel: %s", formatHashes(lf.RegistryFileHashes))
	}
}

func formatHashes(hashes map[string]*string) string {
	var b strings.Builder
	for url, h := range hashes {
		value := "nil"
		if h != nil {
			value = *h
		}
		b.WriteString("\n  " + url + " = " + value)
	}
	return b.String()
}
