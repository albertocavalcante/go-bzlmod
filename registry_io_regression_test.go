package gobzlmod

import (
	"context"
	"net/url"
	"path/filepath"
	"testing"
)

func TestRegistryClientsRejectNullDocuments(t *testing.T) {
	files := map[string]string{
		"modules/alpha/metadata.json":   "null",
		"modules/alpha/1.0/source.json": "null",
	}
	server := boundaryServer(t, map[string]string{
		"/modules/alpha/metadata.json":   "null",
		"/modules/alpha/1.0/source.json": "null",
	})
	for _, base := range []string{server.URL, pathToFileURL(writeTree(t, files))} {
		reg, err := NewRegistry([]string{base})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.GetModuleMetadata(context.Background(), "alpha"); err == nil {
			t.Errorf("%s accepted null metadata", base)
		}
		if _, err := reg.GetModuleSource(context.Background(), "alpha", "1.0"); err == nil {
			t.Errorf("%s accepted null source", base)
		}
	}
}

func TestFileRegistryRoundTripsEscapedPath(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"a # b% [x]/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0"),
	})
	path := filepath.Join(dir, "a # b% [x]")
	base := pathToFileURL(path)
	u, err := url.Parse(base)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || fileURLPath(base) != path {
		t.Fatalf("invalid or lost path in %q: %+v %v", base, u, err)
	}
	reg, err := NewRegistry([]string{base})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.GetModuleFile(context.Background(), "alpha", "1.0"); err != nil {
		t.Fatal(err)
	}
	if got := reg.BaseURL(); got != base {
		t.Fatalf("BaseURL = %q, want %q", got, base)
	}
	// Java URI accepts file:/absolute/path as well as file:///absolute/path.
	reg, err = NewRegistry([]string{"file:" + u.EscapedPath()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.GetModuleFile(context.Background(), "alpha", "1.0"); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryURLRequiresHTTPHost(t *testing.T) {
	for _, raw := range []string{"https:", "https:opaque", "http:///registry"} {
		if _, err := NewRegistry([]string{raw}); err == nil {
			t.Errorf("accepted HTTP registry without host: %q", raw)
		}
	}
}

func TestRegistryModuleIdentity(t *testing.T) {
	for _, wrong := range []string{`module(name = "wrong", version = "1.0")`, `module(version = "1.0")`} {
		server := boundaryServer(t, map[string]string{"/modules/alpha/1.0/MODULE.bazel": wrong})
		dir := writeTree(t, map[string]string{"modules/alpha/1.0/MODULE.bazel": wrong})
		for _, base := range []string{server.URL, pathToFileURL(dir)} {
			reg, err := NewRegistry([]string{base})
			if err != nil {
				t.Fatal(err)
			}
			if info, err := reg.GetModuleFile(context.Background(), "alpha", "1.0"); err == nil {
				t.Errorf("%s accepted a mismatched module: %+v", base, info)
			}
		}
	}
}

func TestRegistryRejectsMismatchedExternalCacheEntry(t *testing.T) {
	ctx := context.Background()
	const name, version = "alpha", "1.0"
	correct := discoveryModule(name, version)
	server := boundaryServer(t, map[string]string{"/modules/alpha/1.0/MODULE.bazel": correct})
	cache := NewMemoryCache()
	scoped := ScopeModuleCache(cache, server.URL)
	if err := scoped.Put(ctx, name, version, []byte(discoveryModule("wrong", version))); err != nil {
		t.Fatal(err)
	}
	reg, err := NewRegistry([]string{server.URL}, WithRegistryCache(cache))
	if err != nil {
		t.Fatal(err)
	}
	info, err := reg.GetModuleFile(ctx, name, version)
	if err != nil || info.Name != name {
		t.Fatalf("GetModuleFile = %+v, %v", info, err)
	}
	content, found, err := scoped.Get(ctx, name, version)
	if err != nil || !found || string(content) != correct {
		t.Fatalf("external cache = %q, %v, %v, want corrected file", content, found, err)
	}
}
