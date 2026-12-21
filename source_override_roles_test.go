package gobzlmod

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const scalarArchiveOverride = `archive_override(module_name="leaf", urls="https://example.com/leaf.tar.gz", integrity="sha256-AAAA")` + "\n"

func TestInactiveRegistrySourceOverrides(t *testing.T) {
	// These registry coordinates contain scalar archive override URLs in BCR.
	// Their own overrides are inactive when another module depends on them.
	for _, coordinate := range []struct{ name, version string }{
		{"pico-sdk", "1.6.0-rc1"}, {"pico-sdk", "2.0.0"}, {"rules_zig", "0.6.1"},
	} {
		t.Run(coordinate.name+"@"+coordinate.version, func(t *testing.T) {
			content := discoveryModule(coordinate.name, coordinate.version) + discoveryDep("leaf", "1.0") + scalarArchiveOverride
			info, err := ParseRegistryModuleContent(content, coordinate.version)
			if err != nil {
				t.Fatal(err)
			}
			if len(info.Overrides) != 1 || info.Overrides[0].Integrity != "sha256-AAAA" || len(info.Overrides[0].URLs) != 0 {
				t.Fatalf("unexpected inspectable override metadata: %+v", info.Overrides)
			}
			files := map[string]string{
				fmt.Sprintf("/modules/%s/%s/MODULE.bazel", coordinate.name, coordinate.version): content,
				"/modules/leaf/1.0/MODULE.bazel":                                                discoveryModule("leaf", "1.0"),
			}
			options := []Option{WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil))}
			result, err := Resolve(context.Background(), ContentSource(discoveryDep(coordinate.name, coordinate.version)), options...)
			if err != nil || !result.HasModule("leaf") || result.Module("leaf").Version != "1.0" {
				t.Fatalf("inactive override changed transitive resolution: %+v, %v", result, err)
			}
			// The same coordinate queried as a pseudo-root must validate the
			// source override, even when no evaluator was configured.
			_, err = Resolve(context.Background(), RegistrySource{Name: coordinate.name, Version: coordinate.version}, options...)
			var bad *BadModuleError
			if !errors.As(err, &bad) || !strings.Contains(err.Error(), "urls") {
				t.Fatalf("active registry override got %v, want invalid urls", err)
			}
		})
	}
}

func TestInactiveSourceOverrideMetadataExtraction(t *testing.T) {
	content := discoveryModule("target", "1.0") + `
archive_override(module_name="alpha", url="https://example.com/alpha", urls=["https://example.com/mirror", 1, "".join(["https://", "example.com/mirror2"])], integrity="sha256-AAAA", strip_prefix="".join(["s", "rc"]))
git_override(module_name="beta", remote="".join(["https://", "example.com/beta.git"]), tag="v1", commit=42)
archive_override(module_name="gamma", urls=("https://example.com/gamma",))
`
	info, err := ParseRegistryModuleContent(content, "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Overrides) != 3 || !slices.Equal(info.Overrides[0].URLs, []string{"https://example.com/alpha", "https://example.com/mirror"}) || info.Overrides[0].Integrity != "sha256-AAAA" || info.Overrides[0].StripPrefix != "" || info.Overrides[1].Remote != "" || info.Overrides[1].Tag != "v1" || info.Overrides[1].Commit != "" || !slices.Equal(info.Overrides[2].URLs, []string{"https://example.com/gamma"}) {
		t.Fatalf("unexpected metadata: %+v", info.Overrides)
	}
	// A local override target is also non-root. Standalone file parsing remains strict.
	dir := writeTree(t, map[string]string{"MODULE.bazel": discoveryModule("local", "1.0") + scalarArchiveOverride})
	filename := filepath.Join(dir, "MODULE.bazel")
	if _, err := ParseModuleFile(filename); err == nil {
		t.Fatal("standalone file parser accepted active scalar urls")
	}
	info, err = parseLocalPathWithEvaluator(context.Background(), dir, ResolutionOptions{})
	if err != nil || len(info.Overrides) != 1 {
		t.Fatalf("local target should ignore its own override metadata: %+v, %v", info, err)
	}
}

func TestSourceOverrideRoleOnEvaluatorOutput(t *testing.T) {
	ctx := context.Background()
	evaluator := func(_ context.Context, filename string, _ []byte, _ string, _, _ bool, _ testEvaluatorRead, emit testEvaluatorEmit) error {
		if err := emit(filename, 1, 1, discoveryModule("target", "1.0")); err != nil {
			return err
		}
		if err := emit(filename, 2, 1, discoveryDep("leaf", "1.0")); err != nil {
			return err
		}
		return emit(filename, 3, 1, scalarArchiveOverride)
	}
	content := discoveryModule("target", "1.0") + computedDep + scalarArchiveOverride
	cfg := registryEvaluation{evaluator: evaluator}
	info, err := cfg.parse(ctx, "target", "1.0", []byte(content))
	if err != nil || !info.Evaluated || len(info.Dependencies) != 1 || len(info.Overrides) != 1 || info.Overrides[0].Integrity != "sha256-AAAA" {
		t.Fatalf("inactive evaluated override failed: %+v, %v", info, err)
	}
	// A computed scalar emitted by an evaluator remains invalid in an active
	// current-version pseudo-root.
	cfg.rootName, cfg.rootVersion = "target", "1.0"
	computedOverride := discoveryModule("target", "1.0") + `archive_override(module_name="leaf", urls=compute())`
	var bad *BadModuleError
	if _, err := cfg.parse(ctx, "target", "1.0", []byte(computedOverride)); !errors.As(err, &bad) {
		t.Fatalf("active evaluator output got %v, want bad module", err)
	}
	// A caller explicitly emulating Bazel 7 can use that version's scalar URL form.
	cfg.bazelVersion = "7.7.0"
	info, err = cfg.parse(ctx, "target", "1.0", []byte(computedOverride))
	if err != nil || !info.Evaluated || len(info.Overrides) != 1 || !slices.Equal(info.Overrides[0].URLs, []string{"https://example.com/leaf.tar.gz"}) {
		t.Fatalf("legacy evaluated override got %+v, %v", info, err)
	}
	info, err = ParseRootModuleContentWithEvaluator(ctx, scalarArchiveOverride, "7.0.0", nil)
	if err != nil || info.Evaluated || len(info.Overrides) != 1 || !slices.Equal(info.Overrides[0].URLs, []string{"https://example.com/leaf.tar.gz"}) {
		t.Fatalf("legacy static override got %+v, %v", info, err)
	}
	if _, err := ParseRootModuleContentWithEvaluator(ctx, scalarArchiveOverride, "9.4.0", evaluator); !errors.As(err, &bad) {
		t.Fatalf("current active scalar override got %v, want bad module", err)
	}
}

func TestUnknownModuleKeywordNeverInvokesEvaluator(t *testing.T) {
	const invalid = `module(name="target", version="1.0", toolchains_to_register=["//:toolchain"])` + "\n" + `bazel_dep(name="leaf", version="1.0")`
	evaluator := func(context.Context, string, []byte, string, bool, bool, testEvaluatorRead, testEvaluatorEmit) error {
		t.Fatal("invalid explicit module() keyword invoked evaluator")
		return nil
	}
	ctx := context.Background()
	var bad *BadModuleError
	if _, err := ParseRootModuleContentWithEvaluator(ctx, invalid, "9.4.0", evaluator); !errors.As(err, &bad) || !strings.Contains(err.Error(), "toolchains_to_register") {
		t.Fatalf("root got %v, want bad module keyword", err)
	}
	cfg := registryEvaluation{evaluator: evaluator}
	if _, err := cfg.parse(ctx, "target", "1.0", []byte(invalid)); !errors.As(err, &bad) {
		t.Fatalf("registry got %v, want bad module keyword", err)
	}
	dir := writeTree(t, map[string]string{"MODULE.bazel": invalid})
	if _, err := ParseModuleFileWithEvaluator(ctx, filepath.Join(dir, "MODULE.bazel"), "7.0.0", evaluator); !errors.As(err, &bad) {
		t.Fatalf("file got %v, want bad module keyword", err)
	}
}

func TestUnknownModuleKeywordOnEvaluatorOutput(t *testing.T) {
	evaluator := func(_ context.Context, filename string, _ []byte, _ string, _, _ bool, _ testEvaluatorRead, emit testEvaluatorEmit) error {
		return emit(filename, 1, 1, `module(name="target", toolchains_to_register=[])`)
	}
	var bad *BadModuleError
	if _, err := ParseRootModuleContentWithEvaluator(context.Background(), computedDep, "9.4.0", evaluator); !errors.As(err, &bad) {
		t.Fatalf("invalid evaluator module() output gave %v, want bad module", err)
	}
}
