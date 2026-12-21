package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gobzlmod "github.com/albertocavalcante/go-bzlmod"
	"github.com/albertocavalcante/go-bzlmod/bazeltools"
	graphpkg "github.com/albertocavalcante/go-bzlmod/graph"
)

const (
	releaseMatrixEnv         = "GO_BZLMOD_E2E_RELEASE_MATRIX"
	releaseMatrixRefreshEnv  = "GO_BZLMOD_E2E_RELEASE_MATRIX_REFRESH"
	releaseMatrixLiveEnv     = "GO_BZLMOD_E2E_RELEASE_MATRIX_LIVE"
	releaseMatrixFixtureEnv  = "GO_BZLMOD_E2E_RELEASE_MATRIX_FIXTURE"
	releaseMatrixModeEnv     = "GO_BZLMOD_E2E_RELEASE_MATRIX_MODE"
	releaseMatrixVersionEnv  = "GO_BZLMOD_E2E_RELEASE_MATRIX_VERSION"
	releaseMatrixRegistryEnv = "GO_BZLMOD_E2E_RELEASE_MATRIX_REGISTRY"
)

type releaseMatrixFixture struct {
	name       string
	modulePath string
}

type releaseMatrixMode struct {
	name                  string
	bazelArgs             []string
	includeBuiltinModules bool
	includeUnusedModules  bool
}

// The saved matrix covers these historical tags. MODULE.tools configuration
// may support newer versions without requiring unverified historical goldens.
var savedReleaseMatrixVersions = []string{
	"6.6.0",
	"7.0.0", "7.0.1", "7.1.0", "7.1.1", "7.1.2", "7.2.0", "7.2.1",
	"7.3.0", "7.3.1", "7.3.2", "7.4.0", "7.4.1", "7.5.0", "7.6.0",
	"7.6.1", "7.6.2", "7.7.0", "7.7.1",
	"8.0.0", "8.0.1", "8.1.0", "8.1.1", "8.2.0", "8.2.1", "8.3.0",
	"8.3.1", "8.4.0", "8.4.1", "8.4.2", "8.5.0", "8.5.1", "8.6.0",
	"9.0.0", "9.0.1", "9.0.2", "9.1.0",
}

func liveReleaseMatrix() bool {
	return os.Getenv(releaseMatrixLiveEnv) != "" || os.Getenv(releaseMatrixRefreshEnv) != ""
}

func releaseMatrixVersions() []string {
	if selected := selectedVersionName(); selected != "" && liveReleaseMatrix() && slices.Contains(bazeltools.SupportedVersions(), selected) {
		return []string{selected}
	}
	return savedReleaseMatrixVersions
}

func requireReleaseMatrixEnabled(t *testing.T) {
	t.Helper()
	if testing.Short() {
		if os.Getenv(releaseMatrixEnv) != "" {
			t.Fatal("explicit release matrix request cannot run in short mode")
		}
		t.Skip("skipping Bazel release matrix in short mode")
	}
	if os.Getenv(releaseMatrixEnv) == "" {
		t.Skipf("set %s=1 to run the Bazel release matrix suite", releaseMatrixEnv)
	}
	var fixtureNames, modeNames []string
	for _, fixture := range releaseMatrixFixtures() {
		fixtureNames = append(fixtureNames, fixture.name)
	}
	for _, mode := range releaseMatrixModes() {
		modeNames = append(modeNames, mode.name)
	}
	for _, filter := range []struct {
		name, value string
		allowed     []string
	}{
		{"fixture", selectedFixtureName(), fixtureNames},
		{"mode", selectedModeName(), modeNames},
		{"version", selectedVersionName(), releaseMatrixVersions()},
	} {
		if filter.value != "" && !slices.Contains(filter.allowed, filter.value) {
			t.Fatalf("unknown release matrix %s filter: %q", filter.name, filter.value)
		}
	}
}

func releaseMatrixFixtures() []releaseMatrixFixture {
	return []releaseMatrixFixture{
		{
			name:       "implicit_tools_only",
			modulePath: filepath.Join("testdata", "fixtures", "implicit_tools_only", "MODULE.bazel"),
		},
		{
			name:       "explicit_rules_java_conflict",
			modulePath: filepath.Join("testdata", "fixtures", "explicit_rules_java_conflict", "MODULE.bazel"),
		},
	}
}

func releaseMatrixModes() []releaseMatrixMode {
	return []releaseMatrixMode{
		{name: "default"},
		{name: "include_builtin", bazelArgs: []string{"--include_builtin"}, includeBuiltinModules: true},
		{name: "include_unused", bazelArgs: []string{"--include_unused"}, includeUnusedModules: true},
	}
}

func selectedFixtureName() string {
	return os.Getenv(releaseMatrixFixtureEnv)
}

func selectedModeName() string {
	return os.Getenv(releaseMatrixModeEnv)
}

func selectedVersionName() string {
	return os.Getenv(releaseMatrixVersionEnv)
}

func readFixtureModule(t *testing.T, fixture releaseMatrixFixture) string {
	t.Helper()
	data, err := os.ReadFile(fixture.modulePath)
	if err != nil {
		t.Fatalf("failed to read fixture %s: %v", fixture.modulePath, err)
	}
	return strings.TrimSpace(string(data))
}

func createVersionedWorkspace(t *testing.T, moduleContent, bazelVersion string) string {
	t.Helper()

	tmpDir := t.TempDir()

	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(tmpDir, name)
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("failed to write %s: %v", name, err)
		}
	}

	write("MODULE.bazel", moduleContent)
	write("WORKSPACE", "")
	write(".bazelversion", bazelVersion)

	return tmpDir
}

func bazelBinaryPath(t *testing.T) string {
	t.Helper()

	if configured := os.Getenv("GO_BZLMOD_E2E_BAZEL"); configured != "" {
		return configured
	}
	if bazeliskBin, err := exec.LookPath("bazelisk"); err == nil {
		return bazeliskBin
	}
	if bazelBin, err := exec.LookPath("bazel"); err == nil {
		return bazelBin
	}
	t.Fatal("bazelisk or bazel is required for e2e release matrix tests")
	return ""
}

func runBazelModGraphJSON(t *testing.T, workspaceDir, bazelVersion, registryURL string, args ...string) *graphpkg.BazelModGraph {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// Each live comparison owns its JVM and its disposable Bazel state.
	cmdArgs := append([]string{
		"--batch",
		"--ignore_all_rc_files",
		"--host_jvm_args=-Xmx1g",
		"--output_user_root=" + t.TempDir(),
		"mod", "graph", "--output=json", "--cycles", "--registry=" + registryURL,
	}, args...)
	binary := bazelBinaryPath(t)
	env := append(os.Environ(), "USE_BAZEL_VERSION="+bazelVersion)
	versionCmd := exec.CommandContext(ctx, binary, "--version")
	versionCmd.Dir = workspaceDir
	versionCmd.Env = env
	actualVersion, err := versionCmd.Output()
	if err != nil || strings.TrimSpace(string(actualVersion)) != "bazel "+bazelVersion {
		t.Fatalf("requested Bazel %s, got %q (%v)", bazelVersion, actualVersion, err)
	}
	cmd := exec.CommandContext(ctx, binary, cmdArgs...)
	cmd.Dir = workspaceDir
	cmd.Env = env

	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			t.Fatalf("bazel mod graph failed for %s: %v\nstderr:\n%s\nstdout:\n%s", bazelVersion, err, exitErr.Stderr, output)
		}
		t.Fatalf("failed to run bazel mod graph for %s: %v", bazelVersion, err)
	}

	var modGraph graphpkg.BazelModGraph
	if err := json.Unmarshal(output, &modGraph); err != nil {
		t.Fatalf("failed to parse bazel mod graph JSON for %s: %v\noutput:\n%s", bazelVersion, err, output)
	}

	return &modGraph
}

func goldenPath(fixtureName, modeName, bazelVersion string) string {
	return filepath.Join("testdata", "goldens", fixtureName, modeName, bazelVersion+".json")
}

func loadOrRefreshGoldenGraph(t *testing.T, fixture releaseMatrixFixture, mode releaseMatrixMode, bazelVersion, registryURL string) *graphpkg.BazelModGraph {
	t.Helper()

	path := goldenPath(fixture.name, mode.name, bazelVersion)
	refresh := os.Getenv(releaseMatrixRefreshEnv) != ""
	live := os.Getenv(releaseMatrixLiveEnv) != ""

	if refresh || live {
		workspaceDir := createVersionedWorkspace(t, readFixtureModule(t, fixture), bazelVersion)
		graph := runBazelModGraphJSON(t, workspaceDir, bazelVersion, registryURL, mode.bazelArgs...)
		if refresh {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatalf("failed to create golden directory for %s: %v", path, err)
			}
			data, err := json.MarshalIndent(graph, "", "  ")
			if err != nil {
				t.Fatalf("failed to marshal golden graph for %s/%s/%s: %v", fixture.name, mode.name, bazelVersion, err)
			}
			if err := os.WriteFile(path, data, 0644); err != nil {
				t.Fatalf("failed to write golden graph %s: %v", path, err)
			}
		}
		return graph
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read golden graph %s: %v\nRun with %s=1 %s=1 to generate it.", path, err, releaseMatrixEnv, releaseMatrixRefreshEnv)
	}

	var graph graphpkg.BazelModGraph
	if err := json.Unmarshal(data, &graph); err != nil {
		t.Fatalf("failed to parse golden graph %s: %v", path, err)
	}
	return &graph
}

func flattenVisibleModules(g *graphpkg.BazelModGraph) []string {
	seen := make(map[string]struct{})
	var walk func(deps []graphpkg.BazelDependency)
	walk = func(deps []graphpkg.BazelDependency) {
		for _, dep := range deps {
			if dep.Key != "" {
				seen[dep.Key] = struct{}{}
			}
			if dep.Unexpanded {
				continue
			}
			walk(dep.Dependencies)
			walk(dep.IndirectDependencies)
		}
	}
	walk(g.Dependencies)
	walk(g.IndirectDependencies)

	result := make([]string, 0, len(seen))
	for key := range seen {
		result = append(result, key)
	}
	slices.Sort(result)
	return result
}

func resolveMatrixLibrary(t *testing.T, fixture releaseMatrixFixture, mode releaseMatrixMode, bazelVersion, registryURL string) (*gobzlmod.ResolutionList, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	opts := gobzlmod.ResolutionOptions{
		Registries:            []string{registryURL},
		BazelVersion:          bazelVersion,
		IncludeBuiltinModules: mode.includeBuiltinModules,
		IncludeUnusedModules:  mode.includeUnusedModules,
	}
	resolution, err := gobzlmod.ResolveContent(ctx, readFixtureModule(t, fixture), opts)
	if err != nil {
		return nil, fmt.Errorf("library resolution failed for %s/%s: %v", bazelVersion, mode.name, err)
	}
	return resolution, nil
}

func flattenVisibleLibraryModules(resolution *gobzlmod.ResolutionList) []string {
	result := make([]string, 0, len(resolution.Modules))
	for _, module := range resolution.Modules {
		version := module.Version
		if version == "" {
			version = "_"
		}
		result = append(result, fmt.Sprintf("%s@%s", module.Name, version))
	}
	slices.Sort(result)
	return result
}

type bazelEdgeProjection struct {
	edges        []string
	ancestors    map[string]bool
	unusedLeaves map[string]bool
}

// Flatten direct edges independent of Bazel's DFS expansion order. A cycle
// closes a direct edge; indirect dependencies represent paths through hidden
// modules, so their shortcut is excluded. Ancestor pairs and displayed leaves
// record the omissions made by historical cycle-disabled output.
func flattenBazelEdges(g *graphpkg.BazelModGraph) bazelEdgeProjection {
	seen := make(map[string]struct{})
	projection := bazelEdgeProjection{
		ancestors:    make(map[string]bool),
		unusedLeaves: make(map[string]bool),
	}
	var walk func(string, []string, []graphpkg.BazelDependency, []graphpkg.BazelDependency, []graphpkg.BazelDependency)
	walk = func(parent string, ancestors []string, deps, cycles, indirect []graphpkg.BazelDependency) {
		visit := func(dep graphpkg.BazelDependency) {
			if dep.Unexpanded {
				return
			}
			for _, ancestor := range ancestors {
				projection.ancestors[dep.Key+" -> "+ancestor] = true
			}
			if len(dep.Dependencies)+len(dep.Cycles)+len(dep.IndirectDependencies) == 0 {
				projection.unusedLeaves[dep.Key] = true
			}
			walk(dep.Key, append(ancestors, dep.Key), dep.Dependencies, dep.Cycles, dep.IndirectDependencies)
		}
		for _, group := range [][]graphpkg.BazelDependency{deps, cycles} {
			for _, dep := range group {
				seen[parent+" -> "+dep.Key] = struct{}{}
				visit(dep)
			}
		}
		for _, dep := range indirect {
			visit(dep)
		}
	}
	walk("<root>", []string{"<root>"}, g.Dependencies, g.Cycles, g.IndirectDependencies)
	projection.edges = make([]string, 0, len(seen))
	for edge := range seen {
		projection.edges = append(projection.edges, edge)
	}
	slices.Sort(projection.edges)
	return projection
}

// These historical saved graphs explicitly contain cycle edges. Earlier
// Bazel releases defaulted to --cycles=false; live runs always set --cycles
// explicitly. See Bazel 7.1.0 ModOptions and ModExecutor.
func savedMatrixShowsCycles(version string) bool {
	switch version {
	case "7.7.0", "7.7.1", "8.5.0", "8.5.1", "8.6.0", "9.0.0", "9.0.1", "9.0.2", "9.1.0":
		return true
	default:
		return false
	}
}

func legacyExtraEdges(projection bazelEdgeProjection, extra []string, resolution *gobzlmod.ResolutionList) (unexpected []string, cycles, unusedLeaves int) {
	unused := make(map[string]bool)
	for _, module := range resolution.Modules {
		if module.Unused {
			key := graphpkg.ModuleKey{Name: module.Name, Version: module.Version}
			unused[key.String()] = true
		}
	}
	for _, edge := range extra {
		source, _, _ := strings.Cut(edge, " -> ")
		switch {
		case projection.ancestors[edge]:
			cycles++
		case projection.unusedLeaves[source] && unused[source]:
			unusedLeaves++
		default:
			unexpected = append(unexpected, edge)
		}
	}
	return
}

func validateMatrixGraph(t *testing.T, resolution *gobzlmod.ResolutionList) {
	t.Helper()
	g := resolution.Graph
	if g == nil || g.Modules[g.Root] == nil {
		t.Fatal("library resolution did not produce a rooted graph")
	}
	nodes := make([]string, 0, len(g.Modules)-1)
	for key, node := range g.Modules {
		if node == nil || node.Key != key {
			t.Fatalf("invalid library graph node %s", key.String())
		}
		if key != g.Root {
			nodes = append(nodes, key.String())
		}
		for _, dep := range node.Dependencies {
			if g.Modules[dep] == nil {
				t.Fatalf("library graph contains dangling edge %s -> %s", key.String(), dep.String())
			}
		}
	}
	slices.Sort(nodes)
	if !slices.Equal(nodes, flattenVisibleLibraryModules(resolution)) {
		t.Fatal("library module list and visible graph nodes disagree")
	}
}

func flattenLibraryEdges(g *graphpkg.Graph) []string {
	keyString := func(key graphpkg.ModuleKey) string {
		if key == g.Root {
			return "<root>"
		}
		return key.String()
	}
	seen := make(map[string]struct{})
	for key, node := range g.Modules {
		for _, dep := range node.Dependencies {
			seen[keyString(key)+" -> "+keyString(dep)] = struct{}{}
		}
	}
	result := make([]string, 0, len(seen))
	for edge := range seen {
		result = append(result, edge)
	}
	slices.Sort(result)
	return result
}

func compareVisibleModules(t *testing.T, fixtureName, modeName, bazelVersion string, want, got []string) {
	t.Helper()
	if slices.Equal(want, got) {
		return
	}
	t.Fatalf(
		"%s/%s visible module mismatch for %s\nbazel-only: %v\nlibrary-only: %v",
		fixtureName,
		modeName,
		bazelVersion,
		diffStrings(want, got),
		diffStrings(got, want),
	)
}

func diffStrings(left, right []string) []string {
	rightSet := make(map[string]struct{}, len(right))
	for _, item := range right {
		rightSet[item] = struct{}{}
	}

	var diff []string
	for _, item := range left {
		if _, ok := rightSet[item]; !ok {
			diff = append(diff, item)
		}
	}
	return diff
}

func TestE2E_BazelReleaseMatrix_VisibleGraphParity(t *testing.T) {
	requireReleaseMatrixEnabled(t)
	registryURL := releaseMatrixRegistry(t)

	for _, fixture := range releaseMatrixFixtures() {
		fixture := fixture
		if selected := selectedFixtureName(); selected != "" && fixture.name != selected {
			continue
		}
		t.Run(fixture.name, func(t *testing.T) {
			for _, mode := range releaseMatrixModes() {
				mode := mode
				if selected := selectedModeName(); selected != "" && mode.name != selected {
					continue
				}
				t.Run(mode.name, func(t *testing.T) {
					for _, bazelVersion := range releaseMatrixVersions() {
						bazelVersion := bazelVersion
						if selected := selectedVersionName(); selected != "" && bazelVersion != selected {
							continue
						}
						t.Run(bazelVersion, func(t *testing.T) {
							golden := loadOrRefreshGoldenGraph(t, fixture, mode, bazelVersion, registryURL)
							want := flattenVisibleModules(golden)
							resolution, err := resolveMatrixLibrary(t, fixture, mode, bazelVersion, registryURL)
							if err != nil {
								t.Fatalf("library resolution failed: %v", err)
							}
							compareVisibleModules(t, fixture.name, mode.name, bazelVersion, want, flattenVisibleLibraryModules(resolution))
							validateMatrixGraph(t, resolution)
							projection := flattenBazelEdges(golden)
							gotEdges := flattenLibraryEdges(resolution.Graph)
							missing := diffStrings(projection.edges, gotEdges)
							extra := diffStrings(gotEdges, projection.edges)
							if !liveReleaseMatrix() && !savedMatrixShowsCycles(bazelVersion) {
								var cycles, unusedLeaves int
								extra, cycles, unusedLeaves = legacyExtraEdges(projection, extra, resolution)
								if cycles+unusedLeaves > 0 {
									t.Logf("legacy display omits %d ancestor cycle edges and %d unused leaf edges", cycles, unusedLeaves)
								}
							}
							if len(missing)+len(extra) != 0 {
								t.Fatalf("direct edge mismatch\nbazel-only: %v\nlibrary-only: %v", missing, extra)
							}
						})
					}
				})
			}
		})
	}
}

func TestReleaseMatrixSavedCoverage(t *testing.T) {
	for _, fixture := range releaseMatrixFixtures() {
		for _, mode := range releaseMatrixModes() {
			paths, err := filepath.Glob(filepath.Join("testdata", "goldens", fixture.name, mode.name, "*.json"))
			if err != nil || len(paths) != len(savedReleaseMatrixVersions) {
				t.Errorf("%s/%s: saved graph inventory contains %d files, want %d (%v)", fixture.name, mode.name, len(paths), len(savedReleaseMatrixVersions), err)
			}
			for _, version := range savedReleaseMatrixVersions {
				if !slices.Contains(bazeltools.SupportedVersions(), version) {
					t.Errorf("missing MODULE.tools configuration for saved release %s", version)
				}
				path := goldenPath(fixture.name, mode.name, version)
				data, err := os.ReadFile(path)
				if err != nil {
					t.Error(err)
					continue
				}
				var graph graphpkg.BazelModGraph
				if err := json.Unmarshal(data, &graph); err != nil || graph.Key != "<root>" {
					t.Errorf("invalid saved graph %s: %v", path, err)
				}
			}
		}
	}
}

func TestLegacyEdgeProjection(t *testing.T) {
	projection := flattenBazelEdges(&graphpkg.BazelModGraph{
		Key: "<root>",
		Dependencies: []graphpkg.BazelDependency{
			{Key: "a@1", Dependencies: []graphpkg.BazelDependency{
				{Key: "b@1"},
				{Key: "discarded@1"},
			}},
		},
	})
	resolution := &gobzlmod.ResolutionList{Modules: []gobzlmod.ModuleToResolve{
		{Name: "discarded", Version: "1", Unused: true},
	}}
	got, cycles, leaves := legacyExtraEdges(projection, []string{
		"b@1 -> a@1",
		"discarded@1 -> unrelated@1",
		"b@1 -> unrelated@1",
	}, resolution)
	if !slices.Equal(got, []string{"b@1 -> unrelated@1"}) || cycles != 1 || leaves != 1 {
		t.Fatalf("unexpected %v, cycles %d, leaves %d", got, cycles, leaves)
	}
}
