package e2e

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gobzlmod "github.com/albertocavalcante/go-bzlmod"
	"github.com/albertocavalcante/starlark-go-bazel/modulefile"
)

// Resolve the four real BCR modules that motivated the bounded evaluator.
// The pinned registry makes the selected versions and nodep counts reproducible.
func TestE2E_PinnedBCRComputedModules(t *testing.T) {
	if os.Getenv(evaluatorLiveEnv) == "" {
		t.Skipf("set %s=1 to resolve the pinned computed BCR modules", evaluatorLiveEnv)
	}
	if testing.Short() {
		t.Fatal("pinned BCR resolution cannot run in short mode")
	}
	if version := selectedVersionName(); version != "" && version != "9.4.0" {
		t.Skip("the four pinned BCR modules target Bazel 9.4.0")
	}
	registryURL := os.Getenv(releaseMatrixRegistryEnv)
	if registryURL == "" {
		registryURL = matrixRegistryBaseURL + loadMatrixRegistrySnapshot(t).Revision
	}
	for _, tc := range []struct {
		name, version string
		modules       int
		directDeps    int
		nodep         int
	}{
		{"rules_kotlin", "2.3.0", 34, 11, 0},
		{"boost.pin_version", "1.88.0", 1, 0, 151},
		{"boost.pin_version", "1.88.0.bcr.1", 1, 0, 156},
		{"boost.pin_version", "1.89.0", 1, 0, 156},
	} {
		t.Run(tc.name+"@"+tc.version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			var nodepCount atomic.Int64
			evaluator := func(ctx context.Context, filename string, content []byte, bazelVersion string,
				registryModule, ignoreDev bool, readInclude func(string) (string, []byte, error),
				emit func(string, int, int, string) error) error {
				return modulefile.EvaluateModule(ctx, filename, content, bazelVersion, registryModule, ignoreDev, readInclude,
					func(file string, line, column int, literal string) error {
						if strings.HasPrefix(literal, "bazel_dep(") && strings.Contains(literal, "repo_name = None") {
							nodepCount.Add(1)
						}
						return emit(file, line, column, literal)
					})
			}
			result, err := gobzlmod.Resolve(ctx, gobzlmod.RegistrySource{Name: tc.name, Version: tc.version},
				gobzlmod.WithRegistries(registryURL),
				gobzlmod.WithBazelVersion("9.4.0"),
				gobzlmod.WithModuleEvaluator(evaluator),
				gobzlmod.WithYankedCheck(false),
				gobzlmod.WithDeprecatedWarnings(false),
			)
			if err != nil {
				t.Fatal(err)
			}
			root := result.Module(tc.name)
			if !result.RootEvaluated || root == nil || !root.Evaluated {
				t.Fatalf("missing computed-root provenance: %+v", root)
			}
			if len(result.Modules) != tc.modules || len(root.Dependencies) != tc.directDeps {
				t.Fatalf("selected modules=%d, direct dependencies=%d; want %d and %d", len(result.Modules), len(root.Dependencies), tc.modules, tc.directDeps)
			}
			if got := int(nodepCount.Load()); got != tc.nodep {
				t.Fatalf("emitted %d nodep constraints, want %d", got, tc.nodep)
			}
			if tc.name == "rules_kotlin" {
				protobuf := result.Module("protobuf")
				if protobuf == nil || protobuf.Version != "33.4" {
					t.Fatalf("computed protobuf dependency: %+v", protobuf)
				}
			} else if edges := flattenLibraryEdges(result.Graph); len(edges) != 0 {
				t.Fatalf("nodep declarations introduced edges: %v", edges)
			}
		})
	}
}
