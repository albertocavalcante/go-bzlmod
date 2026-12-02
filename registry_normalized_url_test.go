package gobzlmod

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const normalizedModule = `module(name = "a", version = "1.1.0")
`

const normalizedSource = `{"url": "https://example.com/a.tar.gz", "integrity": "sha256-AAAA", "strip_prefix": "a-1.1.0"}`

// Bazel builds registry URLs from Version.toString(), which drops build
// metadata (IndexRegistry.constructModuleFileUrl, Bazel 9.3.3), so a module
// at 1.1.0+previous is fetched from modules/a/1.1.0.
func TestRegistryClientRequestsTheNormalizedVersionDirectory(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/modules/a/1.1.0/MODULE.bazel":
			fmt.Fprint(w, normalizedModule)
		case "/modules/a/1.1.0/source.json":
			fmt.Fprint(w, normalizedSource)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newRegistryClient(server.URL)
	if _, err := client.GetModuleFile(context.Background(), "a", "1.1.0+previous"); err != nil {
		t.Fatalf("GetModuleFile: %v", err)
	}
	if _, err := client.GetModuleSource(context.Background(), "a", "1.1.0+previous"); err != nil {
		t.Fatalf("GetModuleSource: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range paths {
		if p == "/modules/a/1.1.0+previous/MODULE.bazel" || p == "/modules/a/1.1.0+previous/source.json" {
			t.Errorf("requested the literal build-metadata path %s (all: %v)", p, paths)
		}
	}
}

func TestLocalRegistryReadsTheNormalizedVersionDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "modules", "a", "1.1.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"MODULE.bazel": normalizedModule, "source.json": normalizedSource} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := newLocalRegistry(root)
	if _, err := reg.GetModuleFile(context.Background(), "a", "1.1.0+previous"); err != nil {
		t.Fatalf("GetModuleFile: %v", err)
	}
	if _, err := reg.GetModuleSource(context.Background(), "a", "1.1.0+previous"); err != nil {
		t.Fatalf("GetModuleSource: %v", err)
	}
}

func TestVendorRegistryHasVersionUsesTheNormalizedDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "modules", "a", "1.1.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "MODULE.bazel"), []byte(normalizedModule), 0o644); err != nil {
		t.Fatal(err)
	}
	vendor := &vendorRegistry{local: newLocalRegistry(root)}
	if !vendor.HasVersion("a", "1.1.0+previous") {
		t.Error("HasVersion(a, 1.1.0+previous) = false, want true")
	}
	if vendor.HasVersion("a", "1.2.0") {
		t.Error("HasVersion(a, 1.2.0) = true, want false")
	}
}
