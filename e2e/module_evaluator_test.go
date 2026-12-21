package e2e

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gobzlmod "github.com/albertocavalcante/go-bzlmod"
	"github.com/albertocavalcante/starlark-go-bazel/modulefile"
)

func writeEvaluatorFixture(t *testing.T, root, path, content string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func evaluatorRegistryURL(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

// Exercises the public callback across the two released libraries without
// adding the interpreter to the dependency graph of the core Go module.
func TestModuleEvaluatorIntegration(t *testing.T) {
	root, registry := t.TempDir(), t.TempDir()
	writeEvaluatorFixture(t, root, "MODULE.bazel", `module(name="root", version="1.0")
include("//:deps.MODULE.bazel")
`)
	writeEvaluatorFixture(t, root, "deps.MODULE.bazel", `[bazel_dep(name=name, version="1.0") for name in ["alpha"]]`)
	writeEvaluatorFixture(t, registry, "modules/alpha/1.0/MODULE.bazel", `module(name="alpha", version="1.0")
True = bool(0)
[bazel_dep(name=name, version=".".join(["1", "0"]), dev_dependency=True) for name in ["beta"]]
`)
	writeEvaluatorFixture(t, registry, "modules/beta/1.0/MODULE.bazel", `module(name="beta", version="1.0")`)
	ctx := context.Background()
	filename := filepath.Join(root, "MODULE.bazel")
	if _, err := gobzlmod.Resolve(ctx, gobzlmod.FileSource(filename), gobzlmod.WithRegistries(evaluatorRegistryURL(registry))); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("static parser should report unsupported input: %v", err)
	}
	info, err := gobzlmod.ParseModuleFileWithEvaluator(ctx, filename, "9.4.0", modulefile.EvaluateModule)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Evaluated || len(info.Dependencies) != 1 {
		t.Fatalf("expected evaluated root with one dependency: %+v", info)
	}
	dep := info.Dependencies[0]
	if !dep.Computed || dep.Name != "alpha" || dep.Position == nil || dep.Position.File != "deps.MODULE.bazel" || dep.Position.Line != 1 || dep.Position.Column < 1 {
		t.Fatalf("unexpected dependency provenance: %+v, position=%+v", dep, dep.Position)
	}
	options := []gobzlmod.Option{gobzlmod.WithRegistries(evaluatorRegistryURL(registry)), gobzlmod.WithModuleEvaluator(modulefile.EvaluateModule)}
	result, err := gobzlmod.Resolve(ctx, gobzlmod.FileSource(filename), options...)
	if err != nil {
		t.Fatal(err)
	}
	if modules := flattenVisibleLibraryModules(result); !slices.Equal(modules, []string{"alpha@1.0", "beta@1.0"}) {
		t.Fatalf("computed module graph: %v", modules)
	}
	if !result.RootEvaluated || !result.Module("alpha").Evaluated || result.Module("beta").Evaluated {
		t.Fatalf("unexpected evaluation flags: %+v", result)
	}
	staticRoot, err := gobzlmod.Resolve(ctx, gobzlmod.ContentSource(`module(name="root", version="1.0")
bazel_dep(name="alpha", version="1.0")`), options...)
	if err != nil {
		t.Fatal(err)
	}
	if staticRoot.RootEvaluated || !staticRoot.Module("alpha").Evaluated || !slices.Equal(flattenLibraryEdges(result.Graph), flattenLibraryEdges(staticRoot.Graph)) {
		t.Fatalf("static and computed roots differ: %+v", staticRoot)
	}
}

func TestModuleEvaluatorComputedOverrideMetadata(t *testing.T) {
	const content = `module(name="root", bazel_compatibility=(">=8.0.0",))
archive_override(module_name="alpha", urls=("/".join(["https:/", "example.com", "alpha.tar.gz"]),), integrity="".join(["sha256-", "AAAA"]))
git_override(module_name="beta", remote="/".join(["https:/", "example.com", "beta.git"]), tag="".join(["v", "1"]))
multiple_version_override(module_name="gamma", versions=(".".join(["1", "0"]), "2.0"))
`
	if _, err := gobzlmod.ParseRootModuleContent(content); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("computed override metadata did not trigger fallback: %v", err)
	}
	info, err := gobzlmod.ParseRootModuleContentWithEvaluator(context.Background(), content, "9.4.0", modulefile.EvaluateModule)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Evaluated || len(info.Overrides) != 3 || !slices.Equal(info.BazelCompatibility, []string{">=8.0.0"}) {
		t.Fatalf("unexpected evaluated module: %+v", info)
	}
	archive, git, multi := info.Overrides[0], info.Overrides[1], info.Overrides[2]
	if !slices.Equal(archive.URLs, []string{"https://example.com/alpha.tar.gz"}) || archive.Integrity != "sha256-AAAA" ||
		git.Remote != "https://example.com/beta.git" || git.Tag != "v1" || !slices.Equal(multi.Versions, []string{"1.0", "2.0"}) {
		t.Fatalf("computed metadata was lost: %+v", info.Overrides)
	}
}

func TestModuleEvaluatorInactiveSourceOverrideAndLegacyURLs(t *testing.T) {
	registry := t.TempDir()
	writeEvaluatorFixture(t, registry, "modules/target/1.0/MODULE.bazel", `module(name="target", version="1.0")
bazel_dep(name="".join(["le", "af"]), version="1.0")
archive_override(module_name="leaf", urls="https://example.com/leaf.tar.gz")
`)
	writeEvaluatorFixture(t, registry, "modules/leaf/1.0/MODULE.bazel", `module(name="leaf", version="1.0")`)
	ctx := context.Background()
	options := []gobzlmod.Option{gobzlmod.WithRegistries(evaluatorRegistryURL(registry)), gobzlmod.WithModuleEvaluator(modulefile.EvaluateModule)}
	result, err := gobzlmod.Resolve(ctx, gobzlmod.ContentSource(`bazel_dep(name="target", version="1.0")`), options...)
	if err != nil || !result.HasModule("leaf") || !result.Module("target").Evaluated || result.Module("leaf").Version != "1.0" {
		t.Fatalf("inactive evaluated override changed registry resolution: %+v, %v", result, err)
	}
	var bad *gobzlmod.BadModuleError
	if _, err := gobzlmod.Resolve(ctx, gobzlmod.RegistrySource{Name: "target", Version: "1.0"}, options...); !errors.As(err, &bad) {
		t.Fatalf("active registry target should reject scalar archive URLs: %v", err)
	}
	// Bazel 7.x accepts scalar archive URLs, including computed strings.
	const legacy = `archive_override(module_name="leaf", urls="".join(["https://", "example.com/leaf.tar.gz"]))`
	info, err := gobzlmod.ParseRootModuleContentWithEvaluator(ctx, legacy, "7.0.0", modulefile.EvaluateModule)
	if err != nil || !info.Evaluated || len(info.Overrides) != 1 || !slices.Equal(info.Overrides[0].URLs, []string{"https://example.com/leaf.tar.gz"}) {
		t.Fatalf("legacy computed URL was lost: %+v, %v", info, err)
	}
	// A call to a shadowed name is not a module() directive.
	info, err = gobzlmod.ParseRootModuleContentWithEvaluator(ctx, "module = dict\nmodule(toolchains_to_register=[])\n", "9.4.0", modulefile.EvaluateModule)
	if err != nil || !info.Evaluated || info.Name != "" {
		t.Fatalf("shadowed module builtin should be evaluated: %+v, %v", info, err)
	}
}

const evaluatorLiveEnv = "GO_BZLMOD_E2E_EVALUATOR_LIVE"

// The saved archive covers two specific static workspaces. The computed root
// and newer releases can introduce additional modules, and native Bazel needs
// source and metadata files. Compare both implementations against the same
// full pinned registry (or a caller-supplied equivalent local registry).
func TestE2E_ModuleEvaluatorNativeParity(t *testing.T) {
	if os.Getenv(evaluatorLiveEnv) == "" {
		t.Skipf("set %s=1 to compare computed declarations against native Bazel", evaluatorLiveEnv)
	}
	if testing.Short() {
		t.Fatal("native module evaluator parity cannot run in short mode")
	}
	versions := []string{"7.0.0", "8.6.0", "9.4.0"}
	if version := selectedVersionName(); version != "" {
		if !slices.Contains(versions, version) {
			t.Fatalf("unsupported evaluator parity test version %q", version)
		}
		versions = []string{version}
	}
	const content = `module(name="root", version="1.0")
bazel_dep(name="bazel_skylib", version=".".join(["1", "5", "0"]))
`
	if _, err := gobzlmod.ParseRootModuleContent(content); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("fixture must require the evaluator: %v", err)
	}
	registryURL := os.Getenv(releaseMatrixRegistryEnv)
	if registryURL == "" {
		registryURL = matrixRegistryBaseURL + loadMatrixRegistrySnapshot(t).Revision
	}
	for _, version := range versions {
		t.Run(version, func(t *testing.T) {
			workspace := createVersionedWorkspace(t, content, version)
			result, err := gobzlmod.Resolve(context.Background(), gobzlmod.FileSource(filepath.Join(workspace, "MODULE.bazel")),
				gobzlmod.WithRegistries(registryURL), gobzlmod.WithBazelVersion(version), gobzlmod.WithModuleEvaluator(modulefile.EvaluateModule))
			if err != nil {
				t.Fatal(err)
			}
			if !result.RootEvaluated {
				t.Fatal("computed root was not evaluated")
			}
			native := runBazelModGraphJSON(t, workspace, version, registryURL)
			validateMatrixGraph(t, result)
			compareVisibleModules(t, "computed_root", "default", version, flattenVisibleModules(native), flattenVisibleLibraryModules(result))
			compareVisibleModules(t, "computed_root", "edges", version, flattenBazelEdges(native).edges, flattenLibraryEdges(result.Graph))
		})
	}
}

// Parse equal dependency sets at increasing sizes. The hook-enabled literal
// workload checks the common static path; the comprehension workload includes
// both static rejection and actual bounded evaluation.
func BenchmarkModuleEvaluatorParsing(b *testing.B) {
	for _, count := range []int{16, 128, 512} {
		var literal strings.Builder
		literal.WriteString("module(name=\"root\")\n")
		for i := range count {
			fmt.Fprintf(&literal, "bazel_dep(name=\"dep_%d\", version=\"1.0\")\n", i)
		}
		computed := fmt.Sprintf("module(name=\"root\")\n[bazel_dep(name=\"dep_\" + str(i), version=\"1.0\") for i in range(%d)]\n", count)
		for _, workload := range []struct {
			name      string
			content   string
			evaluator gobzlmod.ModuleEvaluator
			evaluated bool
		}{
			{"literal", literal.String(), nil, false},
			{"literal_with_hook", literal.String(), modulefile.EvaluateModule, false},
			{"computed_with_hook", computed, modulefile.EvaluateModule, true},
		} {
			b.Run(fmt.Sprintf("%s/%d", workload.name, count), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(workload.content)))
				var info *gobzlmod.ModuleInfo
				for b.Loop() {
					var err error
					info, err = gobzlmod.ParseRootModuleContentWithEvaluator(context.Background(), workload.content, "9.4.0", workload.evaluator)
					if err != nil {
						b.Fatal(err)
					}
				}
				if len(info.Dependencies) != count || info.Evaluated != workload.evaluated {
					b.Fatalf("unexpected result for %s: %+v", workload.name, info)
				}
				for i, dep := range info.Dependencies {
					if dep.Name != fmt.Sprintf("dep_%d", i) || dep.Version != "1.0" {
						b.Fatalf("unexpected dependency %d: %+v", i, dep)
					}
				}
			})
		}
	}
}
