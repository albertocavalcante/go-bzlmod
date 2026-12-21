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
	"sync/atomic"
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
	for _, coordinate := range []string{"1.1.0+previous", "1.1.0", "1.1.0+next"} {
		info, err := client.GetModuleFile(context.Background(), "a", coordinate)
		if err != nil || info.Version != "1.1.0" {
			t.Fatalf("GetModuleFile(%s): info=%+v err=%v", coordinate, info, err)
		}
		if _, err := client.GetModuleSource(context.Background(), "a", coordinate); err != nil {
			t.Fatalf("GetModuleSource: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	counts := map[string]int{}
	for _, p := range paths {
		counts[p]++
		if strings.Contains(p, "+") {
			t.Errorf("requested the literal build-metadata path %s (all: %v)", p, paths)
		}
	}
	if counts["/modules/a/1.1.0/MODULE.bazel"] != 1 || counts["/modules/a/1.1.0/source.json"] != 1 {
		t.Fatalf("equivalent coordinates should share the cache: %v", counts)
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
	first, err := reg.GetModuleFile(context.Background(), "a", "1.1.0+previous")
	if err != nil {
		t.Fatalf("GetModuleFile: %v", err)
	}
	second, err := reg.GetModuleFile(context.Background(), "a", "1.1.0")
	if err != nil || first != second || first.Version != "1.1.0" {
		t.Fatalf("local module identities: %+v, %+v, %v", first, second, err)
	}
	source, err := reg.GetModuleSource(context.Background(), "a", "1.1.0+previous")
	if err != nil {
		t.Fatalf("GetModuleSource: %v", err)
	}
	secondSource, err := reg.GetModuleSource(context.Background(), "a", "1.1.0")
	if err != nil || source != secondSource {
		t.Fatalf("equivalent local source identities: %+v, %+v, %v", source, secondSource, err)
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

// A Bazel ModuleKey uses the normalized Version. Build metadata must not
// create a second registry lookup or allow an equivalent coordinate to
// acquire a different origin.
func TestRegistryChainSharesNormalizedCoordinateOrigin(t *testing.T) {
	var firstPresent atomic.Bool
	var firstRequests atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstRequests.Add(1)
		if firstPresent.Load() {
			fmt.Fprint(w, normalizedModule)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, normalizedModule)
	}))
	defer second.Close()
	chain, err := newRegistryChain([]string{first.URL, second.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, coordinate := range []string{"1.1.0+old", "1.1.0+new", "1.1.0"} {
		info, err := chain.GetModuleFile(ctx, "a", coordinate)
		if err != nil || info.Version != "1.1.0" {
			t.Fatalf("coordinate %q: info=%+v err=%v", coordinate, info, err)
		}
		if got := chain.GetRegistryForVersion("a", coordinate); got != second.URL {
			t.Errorf("coordinate %q: origin=%q, want %q", coordinate, got, second.URL)
		}
		firstPresent.Store(true)
	}
	if got := firstRequests.Load(); got != 1 {
		t.Errorf("first registry requested %d times, want 1", got)
	}
}

func TestRegistrySourceReportsCanonicalVersion(t *testing.T) {
	files := map[string]string{"/modules/a/1.1.0/MODULE.bazel": normalizedModule}
	result, err := Resolve(context.Background(), RegistrySource{Name: "a", Version: "1.1.0+previous"},
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if m := result.Module("a"); m == nil || m.Version != "1.1.0" || result.Graph.Root.Version != m.Version {
		t.Fatalf("module = %+v; root = %v", m, result.Graph.Root)
	}
}
