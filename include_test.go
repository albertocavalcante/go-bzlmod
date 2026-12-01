package gobzlmod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ast "github.com/albertocavalcante/go-bzlmod-ast"
)

// writeTree writes files, keyed by slash-separated path, under a new
// temporary directory and returns it.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var includeRegistry = map[string]string{
	"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0"),
	"/modules/beta/1.0/MODULE.bazel":  discoveryModule("beta", "1.0"),
	"/modules/beta/2.0/MODULE.bazel":  discoveryModule("beta", "2.0"),
	"/modules/gamma/1.0/MODULE.bazel": discoveryModule("gamma", "1.0"),
	"/modules/delta/1.0/MODULE.bazel": discoveryModule("delta", "1.0"),
}

func resolveIncludeTree(t *testing.T, dir string, opts ...Option) (*ResolutionList, error) {
	t.Helper()
	opts = append([]Option{WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(includeRegistry, nil))}, opts...)
	return Resolve(context.Background(), FileSource(filepath.Join(dir, "MODULE.bazel")), opts...)
}

func resolvedCoordinates(list *ResolutionList) []string {
	var got []string
	for _, m := range list.Modules {
		got = append(got, m.Name+"@"+m.Version)
	}
	slices.Sort(got)
	return got
}

func TestFileSourceFollowsIncludes(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel": discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") +
			`include("//:deps.MODULE.bazel")` + "\n" +
			`include("//dev:dev.MODULE.bazel", dev_dependency = True)` + "\n",
		// Nested includes resolve against the module root, and an override
		// in an included file applies to the whole graph.
		"deps.MODULE.bazel": discoveryDep("beta", "1.0") + `include("//third_party:more.MODULE.bazel")` + "\n",
		"third_party/more.MODULE.bazel": discoveryDep("gamma", "1.0") +
			`single_version_override(module_name = "beta", version = "2.0")` + "\n",
		"dev/dev.MODULE.bazel": discoveryDep("delta", "1.0"),
	})

	for _, tc := range []struct {
		name string
		opts []Option
		want []string
	}{
		{"without dev deps", nil, []string{"alpha@1.0", "beta@2.0", "gamma@1.0"}},
		{"with dev deps", []Option{WithDevDeps()}, []string{"alpha@1.0", "beta@2.0", "delta@1.0", "gamma@1.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list, err := resolveIncludeTree(t, dir, tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			if got := resolvedCoordinates(list); !slices.Equal(got, tc.want) {
				t.Fatalf("resolved %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseModuleFileFollowsIncludes(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel":     discoveryModule("root", "1.0") + `include("//:dev.MODULE.bazel", dev_dependency = True)` + "\n",
		"dev.MODULE.bazel": discoveryDep("delta", "1.0"),
	})
	info, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "root" || len(info.Dependencies) != 1 || info.Dependencies[0].Name != "delta" {
		t.Fatalf("got %+v, want root with the included dependency delta", info)
	}
}

func TestLocalPathOverrideFollowsIncludes(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel": discoveryModule("root", "1.0") + discoveryDep("local", "1.0") +
			`local_path_override(module_name = "local", path = "local")` + "\n",
		// A non-root module skips dev_dependency includes, as Bazel does.
		"local/MODULE.bazel": discoveryModule("local", "1.0") +
			`include("//:deps.MODULE.bazel")` + "\n" +
			`include("//:missing.MODULE.bazel", dev_dependency = True)` + "\n",
		"local/deps.MODULE.bazel": discoveryDep("alpha", "1.0"),
	})
	// A non-registry override has no version, as in Bazel.
	list, err := resolveIncludeTree(t, dir, WithDevDeps())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := resolvedCoordinates(list), []string{"alpha@1.0", "local@"}; !slices.Equal(got, want) {
		t.Fatalf("resolved %v, want %v", got, want)
	}
}

func TestIncludeErrors(t *testing.T) {
	root := discoveryModule("root", "1.0")
	for _, tc := range []struct {
		name  string
		files map[string]string
		kind  error
		want  string
	}{
		{
			name:  "missing file",
			files: map[string]string{"MODULE.bazel": root + `include("//:gone.MODULE.bazel")`},
			kind:  ast.ErrIncludeNotFound,
			want:  `MODULE.bazel:2:1`,
		},
		{
			name: "cycle",
			files: map[string]string{
				"MODULE.bazel":   root + `include("//:a.MODULE.bazel")`,
				"a.MODULE.bazel": `include("//:b.MODULE.bazel")`,
				"b.MODULE.bazel": `include("//:a.MODULE.bazel")`,
			},
			kind: ast.ErrIncludeCycle,
			want: `b.MODULE.bazel:1:1`,
		},
		{
			name: "module() in an included file",
			files: map[string]string{
				"MODULE.bazel":      root + `include("//:deps.MODULE.bazel")`,
				"deps.MODULE.bazel": discoveryModule("other", "1.0"),
			},
			kind: ast.ErrIncludeForbiddenStatement,
			want: `deps.MODULE.bazel:1:1`,
		},
		{
			name:  "label outside the main repository",
			files: map[string]string{"MODULE.bazel": root + `include("@other//:deps.MODULE.bazel")`},
			kind:  ast.ErrInvalidIncludeLabel,
			want:  `MODULE.bazel:2:1`,
		},
		{
			name:  "label with a .. segment",
			files: map[string]string{"MODULE.bazel": root + `include("//../outside:deps.MODULE.bazel")`},
			kind:  ast.ErrInvalidIncludeLabel,
			want:  `MODULE.bazel:2:1`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list, err := resolveIncludeTree(t, writeTree(t, tc.files))
			if list != nil || !errors.Is(err, tc.kind) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got result=%v err=%v; want %v at %s", list, err, tc.kind, tc.want)
			}
		})
	}
}

func TestIncludeSymlinkCannotLeaveTheModule(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"ws/MODULE.bazel":      discoveryModule("root", "1.0") + `include("//:deps.MODULE.bazel")`,
		"outside.MODULE.bazel": discoveryDep("alpha", "1.0"),
	})
	if err := os.Symlink(filepath.Join("..", "outside.MODULE.bazel"), filepath.Join(dir, "ws", "deps.MODULE.bazel")); err != nil {
		t.Skipf("cannot create a symlink: %v", err)
	}
	list, err := resolveIncludeTree(t, filepath.Join(dir, "ws"))
	if list != nil || !errors.Is(err, ast.ErrIncludeUnreadable) || !strings.Contains(err.Error(), "MODULE.bazel:2:1") {
		t.Fatalf("got result=%v err=%v; want %v at MODULE.bazel:2:1", list, err, ast.ErrIncludeUnreadable)
	}
}

// Bazel rejects a non-dev include() in a module from a registry
// (ModuleFileFunction.compute, Bazel 9.3.3); go-bzlmod reports it as
// unsupported.
func TestRegistryModuleIncludeIsUnsupported(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0") + `include("//:deps.MODULE.bazel")`,
	}
	result, err := Resolve(context.Background(), ContentSource(discoveryModule("root", "1.0")+discoveryDep("alpha", "1.0")),
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)))
	if result != nil || !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), "alpha@1.0") {
		t.Fatalf("got result=%v err=%v; want ErrUnsupported naming alpha@1.0", result, err)
	}
}

func TestIncludeErrorsDoNotPanicOnBadShape(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel": discoveryModule("root", "1.0") + `include(label = "//:deps.MODULE.bazel")`,
	})
	if list, err := resolveIncludeTree(t, dir); list != nil || err == nil {
		t.Fatalf("got result=%v err=%v; want a parse error", list, err)
	}
}

// ContentSource has no directory to read included files from.
func TestContentSourceIncludeIsUnsupported(t *testing.T) {
	result, err := Resolve(context.Background(), ContentSource(discoveryModule("root", "1.0")+`include("//:deps.MODULE.bazel")`))
	if result != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("included dependencies were not rejected explicitly: result=%v err=%v", result, err)
	}
}
