package gobzlmod

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

// A vendor tree only exposes the directories Bazel can read: the listing and
// the reads agree.
func TestVendorRegistryListsOnlyReadableVersions(t *testing.T) {
	root := t.TempDir()
	for _, v := range []string{"1.0.0", "1.1.0+abc"} {
		dir := filepath.Join(root, "modules", "m", v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "MODULE.bazel"), []byte(`module(name = "m", version = "`+v+`")`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	vendor := &vendorRegistry{local: newLocalRegistry(root)}
	meta, err := vendor.GetModuleMetadata(context.Background(), "m")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(meta.Versions) != "[1.0.0]" {
		t.Fatalf("listed %v, want [1.0.0]", meta.Versions)
	}
	for _, v := range meta.Versions {
		if !vendor.HasVersion("m", v) {
			t.Errorf("listed version %s is not readable", v)
		}
	}
}

// The external cache holds one entry per file: the key is the normalized version.
type recordingCache struct {
	mu   sync.Mutex
	keys []string
}

func (c *recordingCache) Get(_ context.Context, name, version string) ([]byte, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys = append(c.keys, "get "+name+"@"+version)
	return nil, false, nil
}

func (c *recordingCache) Put(_ context.Context, name, version string, _ []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys = append(c.keys, "put "+name+"@"+version)
	return nil
}

func TestExternalCacheKeyUsesTheNormalizedVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, normalizedModule)
	}))
	defer server.Close()
	cache := &recordingCache{}
	client := newRegistryClientWithOptionsAndTrace(server.URL, nil, cache, 0, nil)
	if _, err := client.GetModuleFile(context.Background(), "a", "1.1.0+previous"); err != nil {
		t.Fatal(err)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.keys) != 2 {
		t.Fatalf("cache calls = %v, want a get and a put", cache.keys)
	}
	for _, k := range cache.keys {
		if !strings.HasSuffix(k, "@1.1.0") {
			t.Errorf("cache key %q is not the normalized version", k)
		}
	}
}
