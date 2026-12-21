package gobzlmod

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	ast "github.com/albertocavalcante/go-bzlmod-ast"
)

type testEvaluatorRead = func(string) (string, []byte, error)
type testEvaluatorEmit = func(string, int, int, string) error

const computedDep = `bazel_dep(name = select_name(), version = "1.0")` + "\n"

func TestModuleEvaluatorStaticFirst(t *testing.T) {
	var calls int
	evaluator := func(_ context.Context, filename string, content []byte, bazelVersion string, registryModule, ignoreDev bool, read testEvaluatorRead, emit testEvaluatorEmit) error {
		calls++
		if filename != "MODULE.bazel" || string(content) != computedDep || bazelVersion != "9.3.3" || registryModule || ignoreDev || read != nil {
			return fmt.Errorf("unexpected evaluator input: %q %q %q registry=%t ignoreDev=%t", filename, content, bazelVersion, registryModule, ignoreDev)
		}
		if err := emit(filename, 2, 3, `bazel_dep(name="alpha", version="1.0")`); err != nil {
			return err
		}
		return emit(filename, 4, 5, `bazel_dep(name="beta", version="2.0", repo_name=None)`)
	}
	ctx := context.Background()
	info, err := ParseRootModuleContentWithEvaluator(ctx, discoveryDep("alpha", "1.0"), "9.3.3", evaluator)
	if err != nil || info.Evaluated || len(info.Dependencies) != 1 || info.Dependencies[0].Computed || calls != 0 {
		t.Fatalf("static parsing got %+v, %v, calls=%d", info, err, calls)
	}
	for _, content := range []string{
		`bazel_dep(name = "unterminated`,
		`module(name="one")` + "\n" + `module(name="two")`,
		`bazel_dep(version="1.0")`,
	} {
		if _, err := ParseRootModuleContentWithEvaluator(ctx, content, "9.3.3", evaluator); err == nil || calls != 0 {
			t.Fatalf("invalid input %q invoked evaluator or succeeded: %v, calls=%d", content, err, calls)
		}
	}
	if _, err := ParseRootModuleContent(computedDep); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("without hook: %v", err)
	}
	info, err = ParseRootModuleContentWithEvaluator(ctx, computedDep, "9.3.3", evaluator)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !info.Evaluated || len(info.Dependencies) != 1 || len(info.NodepDependencies) != 1 {
		t.Fatalf("unexpected evaluated result: %+v, calls=%d", info, calls)
	}
	for i, dep := range []Dependency{info.Dependencies[0], info.NodepDependencies[0]} {
		want := SourcePosition{File: "MODULE.bazel", Line: 2 + i*2, Column: 3 + i*2}
		if !dep.Computed || dep.Position == nil || *dep.Position != want {
			t.Fatalf("dependency %+v: got position %+v, want %+v", dep, dep.Position, want)
		}
	}
}

func TestModuleEvaluatorValidatesOutput(t *testing.T) {
	for _, directive := range []string{
		`bazel_dep(name="alpha")` + "\n" + `bazel_dep(name="beta")`,
		`bazel_dep(version="1.0")`,
		`bazel_dep(name=unknown())`,
		`register_toolchains("//:toolchain")`,
	} {
		t.Run(directive, func(t *testing.T) {
			evaluator := func(_ context.Context, filename string, _ []byte, _ string, _, _ bool, _ testEvaluatorRead, emit testEvaluatorEmit) error {
				// Even a callback that ignores the emitter error cannot make invalid output succeed.
				_ = emit(filename, 1, 1, directive)
				return nil
			}
			if info, err := ParseRootModuleContentWithEvaluator(context.Background(), computedDep, "", evaluator); err == nil || info != nil {
				t.Fatalf("invalid evaluator output accepted: %+v, %v", info, err)
			}
		})
	}
	failure := errors.New("evaluation failed")
	evaluator := func(_ context.Context, filename string, _ []byte, _ string, _, _ bool, _ testEvaluatorRead, emit testEvaluatorEmit) error {
		if err := emit(filename, 1, 1, discoveryDep("alpha", "1.0")); err != nil {
			return err
		}
		return failure
	}
	if info, err := ParseRootModuleContentWithEvaluator(context.Background(), computedDep, "", evaluator); !errors.Is(err, failure) || info != nil {
		t.Fatalf("partial evaluation returned %+v, %v", info, err)
	}
}

func TestModuleEvaluatorCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls int
	evaluator := func(_ context.Context, _ string, _ []byte, _ string, _, _ bool, _ testEvaluatorRead, _ testEvaluatorEmit) error {
		calls++
		cancel()
		return nil
	}
	for range 2 {
		if _, err := ParseRootModuleContentWithEvaluator(ctx, computedDep, "", evaluator); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want cancellation", err)
		}
	}
	if _, err := ParseRootModuleContentWithEvaluator(ctx, discoveryModule("root", "1.0"), "", evaluator); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled literal parse returned %v", err)
	}
	if _, err := ParseModuleFileWithEvaluator(ctx, filepath.Join(t.TempDir(), "not-read.MODULE.bazel"), "", evaluator); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled parse attempted filesystem IO: %v", err)
	}
	if calls != 1 {
		t.Fatalf("evaluator ran %d times, want once", calls)
	}
}

func TestModuleEvaluatorFileIncludes(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel":               discoveryModule("root", "1.0") + `include("//sub:deps.MODULE.bazel")`,
		"sub/deps.MODULE.bazel":      computedDep,
		"sub/oversized.MODULE.bazel": strings.Repeat(" ", ast.DefaultIncludeFileBytes+1),
	})
	outside := writeTree(t, map[string]string{"outside.MODULE.bazel": computedDep})
	if err := os.Symlink(filepath.Join(outside, "outside.MODULE.bazel"), filepath.Join(dir, "escape.MODULE.bazel")); err != nil {
		t.Skipf("cannot create a symlink: %v", err)
	}
	rootFile := filepath.Join(dir, "MODULE.bazel")
	evaluator := func(_ context.Context, filename string, _ []byte, _ string, registryModule, ignoreDev bool, read testEvaluatorRead, emit testEvaluatorEmit) error {
		if filename != rootFile || registryModule || ignoreDev || read == nil {
			return fmt.Errorf("invalid file evaluator role")
		}
		for _, label := range []string{"//:../outside.MODULE.bazel", "@other//:deps.MODULE.bazel", "//:escape.MODULE.bazel", "//sub:oversized.MODULE.bazel"} {
			if _, _, err := read(label); err == nil {
				return fmt.Errorf("unsafe include %q succeeded", label)
			}
		}
		path, data, err := read("//sub:deps.MODULE.bazel")
		if err != nil || path != "sub/deps.MODULE.bazel" || string(data) != computedDep {
			return fmt.Errorf("read include: %q %q %v", path, data, err)
		}
		if err := emit(filename, 1, 1, discoveryModule("root", "1.0")); err != nil {
			return err
		}
		return emit(path, 1, 1, discoveryDep("alpha", "1.0"))
	}
	info, err := ParseModuleFileWithEvaluator(context.Background(), rootFile, "", evaluator)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Evaluated || len(info.Dependencies) != 1 || info.Dependencies[0].Position.File != "sub/deps.MODULE.bazel" {
		t.Fatalf("unexpected parsed info %+v", info)
	}
}

func TestModuleEvaluatorRegistryAndOverrideCache(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "9.99") + computedDep,
		"/modules/beta/1.0/MODULE.bazel":  discoveryModule("beta", "1.0"),
	}
	var calls, requests atomic.Int64
	evaluator := func(_ context.Context, filename string, content []byte, _ string, registryModule, ignoreDev bool, read testEvaluatorRead, emit testEvaluatorEmit) error {
		calls.Add(1)
		if !registryModule || !ignoreDev || read != nil || string(content) != files["/modules/alpha/1.0/MODULE.bazel"] {
			return fmt.Errorf("unexpected registry evaluator role or content")
		}
		// The callback receives its own source bytes. A caller's raw cache must
		// never be mutated by an evaluator.
		content[0] = '?'
		if err := emit(filename, 1, 1, discoveryModule("alpha", "9.99")); err != nil {
			return err
		}
		// The registry coordinate is authoritative, and transitive dev dependencies do not participate.
		if err := emit(filename, 2, 1, discoveryDep("beta", "1.0")); err != nil {
			return err
		}
		return emit(filename, 3, 1, `bazel_dep(name="missing", version="1.0", dev_dependency=True)`)
	}
	cache := NewMemoryCache()
	root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") + `single_version_override(module_name="alpha", registry="http://other.test")`
	for range 2 {
		result, err := Resolve(context.Background(), ContentSource(root), WithModuleEvaluator(evaluator), WithDevDeps(),
			WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, &requests)), WithCache(cache))
		if err != nil {
			t.Fatal(err)
		}
		if result.RootEvaluated || !result.Module("alpha").Evaluated || result.Module("beta").Evaluated || !slices.Equal(resolvedCoordinates(result), []string{"alpha@1.0", "beta@1.0"}) {
			t.Fatalf("unexpected resolved result %+v", result)
		}
	}
	if calls.Load() != 2 || requests.Load() != 2 {
		t.Fatalf("raw external cache must avoid fetching but re-evaluate: calls=%d requests=%d", calls.Load(), requests.Load())
	}
}

func TestModuleEvaluatorRegistryTargetAndLocalOverride(t *testing.T) {
	local := writeTree(t, map[string]string{"MODULE.bazel": discoveryModule("local", "1.0") + computedDep})
	reg := writeTree(t, map[string]string{
		"modules/target/1.0/MODULE.bazel": discoveryModule("target", "1.0") + `[bazel_dep(name=name, version="1.0", dev_dependency=True) for name in ["dev"]]`,
		"modules/dev/1.0/MODULE.bazel":    discoveryModule("dev", "1.0"),
	})
	evaluator := func(_ context.Context, filename string, content []byte, _ string, registryModule, ignoreDev bool, read testEvaluatorRead, emit testEvaluatorEmit) error {
		if strings.Contains(string(content), `name="target"`) {
			if !registryModule || ignoreDev || read != nil {
				return fmt.Errorf("invalid pseudo-root evaluator role")
			}
			if err := emit(filename, 1, 1, discoveryModule("target", "1.0")); err != nil {
				return err
			}
			return emit(filename, 2, 1, `bazel_dep(name="dev", version="1.0", dev_dependency=True)`)
		}
		if registryModule || !ignoreDev || read == nil {
			return fmt.Errorf("invalid local override evaluator role")
		}
		return emit(filename, 1, 1, discoveryModule("local", "1.0"))
	}
	result, err := Resolve(context.Background(), RegistrySource{Name: "target", Version: "1.0"}, WithDevDeps(), WithModuleEvaluator(evaluator), WithRegistries(pathToFileURL(reg)))
	if err != nil {
		t.Fatal(err)
	}
	if !result.RootEvaluated || !result.Module("target").Evaluated || !result.HasModule("dev") {
		t.Fatalf("unexpected registry target result: %+v", result)
	}
	root := discoveryModule("root", "1.0") + discoveryDep("local", "1.0") + fmt.Sprintf("local_path_override(module_name=\"local\", path=%q)", local)
	result, err = Resolve(context.Background(), ContentSource(root), WithDevDeps(), WithModuleEvaluator(evaluator), WithRegistries(pathToFileURL(reg)))
	if err != nil {
		t.Fatal(err)
	}
	if result.RootEvaluated || !result.Module("local").Evaluated {
		t.Fatalf("unexpected local override result: %+v", result)
	}
}

func TestModuleEvaluatorContentSourceAndRegistryIdentity(t *testing.T) {
	ctx := context.Background()
	evaluator := func(_ context.Context, filename string, _ []byte, _ string, registryModule, ignoreDev bool, read testEvaluatorRead, emit testEvaluatorEmit) error {
		if !ignoreDev || read != nil {
			return fmt.Errorf("unexpected content evaluator role")
		}
		if registryModule {
			return emit(filename, 1, 1, discoveryModule("wrong", "1.0"))
		}
		return emit(filename, 1, 1, discoveryDep("alpha", "1.0"))
	}
	files := map[string]string{"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0")}
	result, err := Resolve(ctx, ContentSource(computedDep), WithModuleEvaluator(evaluator), WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err != nil || !result.RootEvaluated || !result.HasModule("alpha") {
		t.Fatalf("default content resolution did not evaluate: %+v, %v", result, err)
	}
	files["/modules/alpha/1.0/MODULE.bazel"] = computedDep
	result, err = Resolve(ctx, RegistrySource{Name: "alpha", Version: "1.0"}, WithModuleEvaluator(evaluator), WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err == nil || result != nil || !strings.Contains(err.Error(), `does not match requested module "alpha"`) {
		t.Fatalf("evaluator output mismatched registry identity: %+v, %v", result, err)
	}
}

func TestModuleEvaluatorShadowedPredeclaredConstants(t *testing.T) {
	for _, content := range []string{
		`True = bool(0)` + "\n" + `bazel_dep(name="alpha", version="1.0", dev_dependency=True)`,
		`False = bool(1)` + "\n" + `bazel_dep(name="alpha", version="1.0", dev_dependency=False)`,
		`None = "alpha"` + "\n" + `bazel_dep(name="alpha", version="1.0", repo_name=None)`,
	} {
		if _, err := ParseRootModuleContent(content); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("shadowed literal %q was accepted: %v", content, err)
		}
	}
	content := `module(name="alpha", version="1.0")
True = bool(0)
[bazel_dep(name=name, version="1.0", dev_dependency=True) for name in ["beta"]]
`
	if _, err := ParseRegistryModuleContent(content, "1.0"); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("registry dropped comprehension depending on shadowed True: %v", err)
	}
}

func TestStaticModulePreflightLimits(t *testing.T) {
	for name, input := range map[string]string{
		"bytes":      strings.Repeat("#", maxStaticModuleBytes+1),
		"nesting":    strings.Repeat("(", maxStaticNesting+1) + "0" + strings.Repeat(")", maxStaticNesting+1),
		"operators":  strings.Repeat("not ", maxStaticOperators+1) + "True",
		"statements": strings.Repeat("1\n", maxStaticStatements+1),
		"comments":   strings.Repeat("#\n", maxStaticStatements+1),
		"tokens":     strings.Repeat("1+2+3+4+5+6+7+8+9\n", maxStaticTokens/17+1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseRootModuleContentWithEvaluator(context.Background(), input, "", func(context.Context, string, []byte, string, bool, bool, testEvaluatorRead, testEvaluatorEmit) error {
				t.Fatal("evaluator must not run on a static input limit error")
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "limit") || errors.Is(err, errors.ErrUnsupported) {
				t.Fatalf("expected limit error, got %v", err)
			}
		})
	}
	text := strings.Repeat("(", maxStaticNesting+1)
	if _, err := ParseRootModuleContent("# " + text + "\nignored = \"\"\"" + text + "\"\"\"\n"); err != nil {
		t.Fatalf("strings or comments triggered preflight: %v", err)
	}
}
