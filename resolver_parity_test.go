package gobzlmod

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/albertocavalcante/go-bzlmod/bazeltools"
	"github.com/albertocavalcante/go-bzlmod/graph"
	"github.com/albertocavalcante/go-bzlmod/selection"
)

func TestUnusedBuiltinOnlyVersionsStayHidden(t *testing.T) {
	// Both original and selected versions are reachable through bazel_tools,
	// but neither is reachable from the user's empty root.
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/modules/tool_a/1/MODULE.bazel":
			fmt.Fprint(w, `module(name = "tool_a", version = "1")
bazel_dep(name = "shared", version = "1")`)
		case "/modules/tool_b/1/MODULE.bazel":
			fmt.Fprint(w, `module(name = "tool_b", version = "1")
bazel_dep(name = "shared", version = "2")`)
		case "/modules/shared/1/MODULE.bazel":
			fmt.Fprint(w, `module(name = "shared", version = "1")`)
		case "/modules/shared/2/MODULE.bazel":
			fmt.Fprint(w, `module(name = "shared", version = "2")`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer registry.Close()

	lookup := func(string) []bazeltools.ToolDep {
		return []bazeltools.ToolDep{{Name: "tool_a", Version: "1"}, {Name: "tool_b", Version: "1"}}
	}
	result, err := Resolve(context.Background(), ContentSource(`module(name = "root")`),
		WithRegistries(registry.URL), WithBazelVersion("8.2.1"), WithBazelToolsLookup(lookup), WithIncludeUnusedModules(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Modules) != 0 || len(result.Graph.Modules) != 1 {
		t.Fatalf("want only the root in graph, got modules=%v graph=%v", result.Modules, result.Graph.Modules)
	}

	result, err = Resolve(context.Background(), ContentSource(`module(name = "root")`),
		WithRegistries(registry.URL), WithBazelVersion("8.2.1"), WithBazelToolsLookup(lookup),
		WithIncludeUnusedModules(true), WithIncludeBuiltinModules(true))
	if err != nil {
		t.Fatal(err)
	}
	old := result.Graph.Get(graph.ModuleKey{Name: "shared", Version: "1"})
	if old == nil || !slices.Equal(old.Dependents, []graph.ModuleKey{{Name: "tool_a", Version: "1"}}) {
		t.Fatalf("expected tool_a's original shared edge, got %v", old)
	}
}

func TestUnusedOverrideCoordinateIsInspectionOnly(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/modules/dep/2/MODULE.bazel" {
			t.Errorf("unexpected registry IO for %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `module(name = "dep", version = "2")`)
	}))
	defer registry.Close()

	result, err := Resolve(context.Background(), ContentSource(`module(name = "root")
bazel_dep(name = "dep", version = "1")
single_version_override(module_name = "dep", version = "2")
`), WithRegistries(registry.URL), WithIncludeUnusedModules(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Modules) != 2 {
		t.Fatalf("want both original and selected coordinates, got %v", result.Modules)
	}
	old := result.Modules[0]
	if old.Key() != "dep@1" || !old.Unused || !old.DependenciesUnknown || old.Registry != "" {
		t.Fatalf("expected unloaded original coordinate, got %+v", old)
	}
	if result.Modules[1].Key() != "dep@2" || result.Modules[1].Unused {
		t.Fatalf("expected selected coordinate, got %+v", result.Modules[1])
	}
}

func TestResolutionNormalizesVersionIdentity(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/modules/left/1/MODULE.bazel":
			fmt.Fprint(w, `module(name = "left", version = "1")
bazel_dep(name = "shared", version = "2+left")`)
		case "/modules/right/1/MODULE.bazel":
			fmt.Fprint(w, `module(name = "right", version = "1")
bazel_dep(name = "shared", version = "2+right")`)
		case "/modules/shared/2/MODULE.bazel":
			fmt.Fprint(w, `module(name = "shared", version = "2")`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer registry.Close()

	result, err := Resolve(context.Background(), ContentSource(`module(name = "root", version = "1+meta")
bazel_dep(name = "left", version = "1")
bazel_dep(name = "right", version = "1")`), WithRegistries(registry.URL), WithIncludeUnusedModules(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Modules) != 3 || result.Graph.Root.Version != "1" {
		t.Fatalf("want three canonical modules and root@1, got %v and %v", result.Modules, result.Graph.Root)
	}
	shared := result.Graph.Get(graph.ModuleKey{Name: "shared", Version: "2"})
	if shared == nil || shared.RequestedVersions[graph.ModuleKey{Name: "left", Version: "1"}] != "2+left" ||
		shared.RequestedVersions[graph.ModuleKey{Name: "right", Version: "1"}] != "2+right" {
		t.Fatalf("expected canonical shared module with original requested spellings, got %v", shared)
	}
}

func TestOverrideOnNonexistentModuleFails(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("unexpected registry request: %s", req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer registry.Close()
	_, err := Resolve(context.Background(), ContentSource(`module(name = "root")
single_version_override(module_name = "missing", version = "1")
`), WithRegistries(registry.URL))
	var bad *BadModuleError
	if !errors.As(err, &bad) {
		t.Fatalf("want BadModuleError for missing override, got %v", err)
	}
	// Bazel 6.6.0 had no verifyAllOverridesAreOnExistentModules check.
	_, err = Resolve(context.Background(), ContentSource(`module(name = "root")
single_version_override(module_name = "missing", version = "1")
`), WithRegistries(registry.URL), WithBazelVersion("6.6.0"),
		WithBazelToolsLookup(func(string) []bazeltools.ToolDep { return nil }))
	if err != nil {
		t.Fatalf("Bazel 6.6.0 should allow unused overrides: %v", err)
	}
}

func TestSelectionRejectsAliasesConvergingOnSameVersion(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1/MODULE.bazel": discoveryModule("alpha", "1"),
		"/modules/alpha/2/MODULE.bazel": discoveryModule("alpha", "2"),
	}
	root := `module(name = "root")
bazel_dep(name = "alpha", version = "1", repo_name = "alpha_old")
bazel_dep(name = "alpha", version = "2", repo_name = "alpha_new")
`
	_, err := Resolve(context.Background(), ContentSource(root), WithRegistries("http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(files, nil)))
	var selectionErr *selection.SelectionError
	if !errors.As(err, &selectionErr) || !strings.Contains(err.Error(), "at least twice") {
		t.Fatalf("want duplicate selected-coordinate error, got %v", err)
	}
}

func TestRepositoryAliasCollisions(t *testing.T) {
	for _, tc := range []struct {
		name, root, bazelVersion, alias string
	}{
		{"distinct modules", `module(name = "root")
bazel_dep(name = "left", version = "1", repo_name = "shared")
bazel_dep(name = "right", version = "1", repo_name = "shared")`, "", "shared"},
		{"default alias", `module(name = "root")
bazel_dep(name = "left", version = "1")
bazel_dep(name = "right", version = "1", repo_name = "left")`, "", "left"},
		{"ignored dev alias", `module(name = "root")
bazel_dep(name = "left", version = "1")
bazel_dep(name = "right", version = "1", repo_name = "left", dev_dependency = True)`, "", "left"},
		{"own default alias", `module(name = "root")
bazel_dep(name = "left", version = "1", repo_name = "root")`, "", "root"},
		{"own explicit alias", `module(name = "root", repo_name = "self")
bazel_dep(name = "left", version = "1", repo_name = "self")`, "", "self"},
		{"implicit builtin alias", `module(name = "root")
bazel_dep(name = "left", version = "1", repo_name = "bazel_tools")`, "9.3.3", "bazel_tools"},
		{"own alias builtin collision", `module(name = "root", repo_name = "local_config_platform")`, "8.2.1", "local_config_platform"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				t.Errorf("unexpected registry request: %s", req.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer registry.Close()
			_, err := Resolve(context.Background(), ContentSource(tc.root), WithRegistries(registry.URL),
				WithBazelVersion(tc.bazelVersion), WithBazelToolsLookup(func(string) []bazeltools.ToolDep { return nil }))
			var bad *BadModuleError
			if !errors.As(err, &bad) || !strings.Contains(err.Error(), tc.alias) || !strings.Contains(err.Error(), "already defined") {
				t.Fatalf("want repo name collision for %q, got %v", tc.alias, err)
			}
		})
	}
}

func TestRepositoryAliasCollisionInTransitiveModule(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1/MODULE.bazel": `module(name = "alpha")
bazel_dep(name = "left", version = "1")
bazel_dep(name = "right", version = "1", repo_name = "left", dev_dependency = True)`,
	}
	_, err := Resolve(context.Background(), ContentSource(`module(name = "root")
bazel_dep(name = "alpha", version = "1")`), WithRegistries("http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(files, nil)))
	var bad *BadModuleError
	if !errors.As(err, &bad) || !strings.Contains(err.Error(), "already defined") {
		t.Fatalf("want ignored dev alias collision in transitive module, got %v", err)
	}
}

func TestExplicitOwnRepoNamePreservesDefaultModuleAlias(t *testing.T) {
	source := `module(name = "root", repo_name = "self")
bazel_dep(name = "alpha", version = "1", repo_name = "root")
bazel_dep(name = "alpha", version = "1", repo_name = None)`
	info, err := ParseModuleContent(source)
	if err != nil || info.RepoName != "self" {
		t.Fatalf("want explicit module repo_name, got %v, %v", info, err)
	}
	files := map[string]string{"/modules/alpha/1/MODULE.bazel": discoveryModule("alpha", "1")}
	result, err := Resolve(context.Background(), ContentSource(source), WithRegistries("http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Graph.Get(result.Graph.Root).RepositoryAliases["root"]; got != (graph.ModuleKey{Name: "alpha", Version: "1"}) {
		t.Fatalf("unexpected alias target: %s", got)
	}
}

func TestOwnRepoNameLiteralValidation(t *testing.T) {
	for _, input := range []string{
		`module(name = "root", repo_name = make_name())`,
		`module(name = "root", repo_name = "bad+name")`,
	} {
		if _, err := ParseModuleContent(input); err == nil {
			t.Fatalf("expected invalid or computed repo_name rejection: %s", input)
		}
	}
	// The tagged reference accepts digit-leading repo names from 8.3 onward.
	for _, tc := range []struct {
		version string
		allowed bool
	}{{"8.2.1", false}, {"8.3.0", true}} {
		_, err := Resolve(context.Background(), ContentSource(`module(name = "root", repo_name = "1self")`),
			WithBazelVersion(tc.version), WithBazelToolsLookup(func(string) []bazeltools.ToolDep { return nil }))
		if (err == nil) != tc.allowed {
			t.Fatalf("Bazel %s allowed=%v, err=%v", tc.version, tc.allowed, err)
		}
	}
}

func TestCustomToolLookupKeepsOrdinaryDependencies(t *testing.T) {
	files := map[string]string{"/modules/rules_apple/1/MODULE.bazel": discoveryModule("rules_apple", "1")}
	result, err := Resolve(context.Background(), ContentSource(`module(name = "root")`),
		WithBazelVersion("9.3.3"), WithBazelToolsLookup(func(string) []bazeltools.ToolDep {
			return []bazeltools.ToolDep{{Name: "rules_apple", Version: "1"}}
		}), WithIncludeBuiltinModules(true), WithRegistries("http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err != nil || !result.HasModule("rules_apple") {
		t.Fatalf("custom lookup dependency should be ordinary: %v, %v", result, err)
	}
}
