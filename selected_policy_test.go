package gobzlmod

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/albertocavalcante/go-bzlmod/bazeltools"
	lockpkg "github.com/albertocavalcante/go-bzlmod/lockfile"
)

func TestRootBazelCompatibilityCheckedWithoutVisibleDependencies(t *testing.T) {
	const content = "module(name = 'root', version = '1', bazel_compatibility = ['>=10.0.0'])"
	opts := []Option{
		WithBazelVersion("9.3.3"), WithBazelToolsLookup(func(string) []bazeltools.ToolDep { return nil }),
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(nil, nil)),
	}
	_, err := Resolve(context.Background(), ContentSource(content), append(opts, WithBazelCompatibilityMode(BazelCompatibilityError))...)
	var incompatible *BazelIncompatibilityError
	if !errors.As(err, &incompatible) || len(incompatible.Modules) != 1 || incompatible.Modules[0].Name != "root" {
		t.Fatalf("err = %v, want incompatible root", err)
	}
	list, err := Resolve(context.Background(), ContentSource(content), append(opts, WithBazelCompatibilityMode(BazelCompatibilityWarn))...)
	if err != nil || len(list.Modules) != 0 || len(list.Warnings) != 1 || !strings.Contains(list.Warnings[0], "root@1") {
		t.Fatalf("list = %+v, err = %v, want warning for root", list, err)
	}
}

func TestSelectedHiddenBuiltinYankAndTrace(t *testing.T) {
	files := map[string]string{
		"/modules/hidden/1/MODULE.bazel": discoveryModule("hidden", "1"),
		"/modules/hidden/metadata.json":  `{"versions":["1"],"yanked_versions":{"1":"broken"}}`,
		"/modules/hidden/1/source.json":  `{"url":"https://example.com/hidden.tar.gz"}`,
	}
	opts := []Option{
		WithBazelVersion("9.3.3"), WithBazelToolsLookup(func(string) []bazeltools.ToolDep {
			return []bazeltools.ToolDep{{Name: "hidden", Version: "1"}}
		}),
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)),
		WithYankedCheck(true), WithYankedBehavior(YankedVersionError),
	}
	_, err := Resolve(context.Background(), ContentSource(discoveryModule("root", "1")), opts...)
	var yanked *YankedVersionsError
	if !errors.As(err, &yanked) || len(yanked.Modules) != 1 || yanked.Modules[0].Name != "hidden" {
		t.Fatalf("err = %v, want hidden selected yanked version", err)
	}
	opts = append(opts, WithAllowedYankedVersions("hidden@1"), WithRegistryTrace())
	list, err := Resolve(context.Background(), ContentSource(discoveryModule("root", "1")), opts...)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Modules) != 0 {
		t.Fatalf("unexpected visible builtins: %+v", list.Modules)
	}
	if hash := list.RegistryFileHashes["http://registry.test/modules/hidden/1/source.json"]; hash == nil {
		t.Error("selected hidden module source was not traced")
	}
	if !list.ToLockfile().IsYankedVersionAllowed(lockpkg.ModuleKey{Name: "hidden", Version: "1"}) {
		t.Error("selected hidden allowed yank was not exported")
	}
}

func TestUnusedCoordinatesDoNotRunSelectedModuleChecks(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1/MODULE.bazel": "module(name = 'alpha', version = '1', bazel_compatibility = ['>=10.0.0'])",
		"/modules/alpha/2/MODULE.bazel": discoveryModule("alpha", "2"),
		"/modules/alpha/metadata.json":  `{"versions":["1","2"],"yanked_versions":{"1":"broken"}}`,
		"/modules/alpha/2/source.json":  `{"url":"https://example.com/alpha.tar.gz"}`,
		"/modules/beta/1/MODULE.bazel":  discoveryModule("beta", "1") + discoveryDep("alpha", "2"),
		"/modules/beta/1/source.json":   `{"url":"https://example.com/beta.tar.gz"}`,
	}
	root := discoveryModule("root", "1") + discoveryDep("alpha", "1") + discoveryDep("beta", "1")
	list, err := Resolve(context.Background(), ContentSource(root),
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)),
		WithBazelVersion("9.3.3"), WithBazelToolsLookup(func(string) []bazeltools.ToolDep { return nil }),
		WithIncludeUnusedModules(true), WithYankedCheck(true), WithYankedBehavior(YankedVersionError),
		WithBazelCompatibilityMode(BazelCompatibilityError), WithRegistryTrace())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, module := range list.Modules {
		if module.Name == "alpha" && module.Version == "1" {
			found = true
			if !module.Unused || module.Yanked || module.IsBazelIncompatible || module.Source != nil {
				t.Fatalf("unused module got selected-only checks: %+v", module)
			}
		}
	}
	if !found {
		t.Fatal("unused alpha@1 was not visible")
	}
	if _, ok := list.RegistryFileHashes["http://registry.test/modules/alpha/1/source.json"]; ok {
		t.Error("unused module's source was accessed")
	}
}

func TestMalformedYankedMetadataLeavesStatusUnknown(t *testing.T) {
	for _, data := range []string{
		`{"versions":["1"],"yanked_versions":{"1":"broken","1/invalid":"bad"}}`,
		`{"versions":["1"],"yanked_versions":{"1":"broken","1+meta":"duplicate"}}`,
	} {
		files := map[string]string{
			"/modules/alpha/1/MODULE.bazel": discoveryModule("alpha", "1"),
			"/modules/alpha/metadata.json":  data,
		}
		root := discoveryModule("root", "1") + discoveryDep("alpha", "1")
		list, err := Resolve(context.Background(), ContentSource(root),
			WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)),
			WithYankedCheck(true), WithYankedBehavior(YankedVersionError))
		if err != nil {
			t.Fatal(err)
		}
		module := list.Module("alpha")
		if module == nil || module.Yanked || module.MetadataError == "" || len(list.Warnings) == 0 {
			t.Fatalf("module = %+v, want unknown yank status with warning", module)
		}
	}
}

func TestRegistryTargetMalformedYankedMetadataWarns(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1/MODULE.bazel": discoveryModule("alpha", "1"),
		"/modules/alpha/metadata.json":  `{"versions":["1"],"yanked_versions":{"bad/version":"bad"}}`,
	}
	list, err := Resolve(context.Background(), RegistrySource{Name: "alpha", Version: "1"},
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)),
		WithYankedCheck(true), WithYankedBehavior(YankedVersionError))
	if err != nil {
		t.Fatal(err)
	}
	module := list.Module("alpha")
	if module == nil || module.MetadataError == "" || len(list.Warnings) == 0 {
		t.Fatalf("target = %+v, warnings = %v, want unreadable-metadata warning", module, list.Warnings)
	}
}
