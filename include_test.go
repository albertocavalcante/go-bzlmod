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

// A module from a registry may call include() only with dev_dependency =
// True, which Bazel then ignores; any other include() fails the module
// (ModuleFileFunction.compute and ModuleThreadContext.include, Bazel 9.3.3).
func TestRegistryModuleIncludes(t *testing.T) {
	const notAllowed = "include() directive found at MODULE.bazel:2:1, but it can only be used in the root module or in modules with non-registry overrides"
	const badShape = "MODULE.bazel:2:1: the `include` directive MUST be called with one positional string literal argument and, optionally, `dev_dependency` as a boolean literal"
	for _, tc := range []struct {
		name, include, wantErr string
	}{
		{"dev include is ignored", `include("//:dev.MODULE.bazel", dev_dependency = True)`, ""},
		{"include", `include("//:deps.MODULE.bazel")`, notAllowed},
		{"dev_dependency = False", `include("//:deps.MODULE.bazel", dev_dependency = False)`, notAllowed},
		{"label keyword", `include(label = "//:dev.MODULE.bazel", dev_dependency = True)`, badShape},
		{"computed label", `include(LABEL, dev_dependency = True)`, badShape},
		{"computed dev_dependency", `include("//:dev.MODULE.bazel", dev_dependency = DEV)`, badShape},
		{
			"malformed after non-dev", `include("//:deps.MODULE.bazel")` + "\n" + `include(label = "//:x.MODULE.bazel")`,
			strings.Replace(badShape, "MODULE.bazel:2:1", "MODULE.bazel:3:1", 1),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0") + tc.include + "\n" + discoveryDep("beta", "1.0"),
				"/modules/beta/1.0/MODULE.bazel":  discoveryModule("beta", "1.0"),
			}
			result, err := Resolve(context.Background(), ContentSource(discoveryModule("root", "1.0")+discoveryDep("alpha", "1.0")),
				WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got, want := resolvedCoordinates(result), []string{"alpha@1.0", "beta@1.0"}; !slices.Equal(got, want) {
					t.Fatalf("resolved %v, want %v", got, want)
				}
				return
			}
			var bad *BadModuleError
			if result != nil || !errors.As(err, &bad) || bad.Error() != tc.wantErr || errors.Is(err, errors.ErrUnsupported) ||
				!strings.Contains(err.Error(), "alpha@1.0") {
				t.Fatalf("got result=%v err=%v; want a BadModuleError %q naming alpha@1.0", result, err, tc.wantErr)
			}
		})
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

func TestResolveContentRootWithoutModule(t *testing.T) {
	list, err := Resolve(context.Background(), ContentSource(discoveryDep("alpha", "1.0")),
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(includeRegistry, nil)))
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if got := resolvedCoordinates(list); !slices.Contains(got, "alpha@1.0") {
		t.Errorf("resolved %v; want alpha@1.0 among them", got)
	}
}

func TestFileSourceRootWithoutModule(t *testing.T) {
	t.Run("dependencies only", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"MODULE.bazel": discoveryDep("alpha", "1.0")})
		list, err := resolveIncludeTree(t, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := resolvedCoordinates(list); !slices.Contains(got, "alpha@1.0") {
			t.Fatalf("resolved %v, want alpha@1.0 among them", got)
		}
	})
	t.Run("with include", func(t *testing.T) {
		dir := writeTree(t, map[string]string{
			"MODULE.bazel":      `include("//:deps.MODULE.bazel")` + "\n",
			"deps.MODULE.bazel": discoveryDep("alpha", "1.0"),
		})
		list, err := resolveIncludeTree(t, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := resolvedCoordinates(list); !slices.Contains(got, "alpha@1.0") {
			t.Fatalf("resolved %v, want alpha@1.0 among them", got)
		}
	})
}

func TestModuleFileWithoutModuleStillRequiredOutsideRoot(t *testing.T) {
	dir := writeTree(t, map[string]string{"MODULE.bazel": discoveryDep("alpha", "1.0")})
	if _, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel")); err == nil || !strings.Contains(err.Error(), "no module() declaration found") {
		t.Errorf("ParseModuleFile error = %v; want missing module() error", err)
	}
	if _, err := parseLocalPathOverrideModule(dir); err == nil || !strings.Contains(err.Error(), "no module() declaration found") {
		t.Errorf("parseLocalPathOverrideModule error = %v; want missing module() error", err)
	}
}

// Bazel drops parentheses around an argument, so include(("//:x"), ...) has
// the shape of include("//:x").
func TestIncludeShapeIgnoresParentheses(t *testing.T) {
	_, err := ParseRegistryModuleContent("module(name = 'm', version = '1')\ninclude((\"//:x.MODULE.bazel\"), dev_dependency = (True))\n", "1")
	if err != nil {
		t.Errorf("err = %v, want the dev include accepted", err)
	}
}

func TestIncludeConstantsAreFileScoped(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel":      "module(name = 'root')\nV = '1'\ninclude('//:deps.MODULE.bazel')\nbazel_dep(name = 'alpha', version = V)\n",
		"deps.MODULE.bazel": "V = '2'\nbazel_dep(name = 'beta', version = V)\n",
	})
	info, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel"))
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Dependencies) != 2 || info.Dependencies[0].Version != "2" || info.Dependencies[1].Version != "1" {
		t.Fatalf("dependencies = %+v, want each file's V", info.Dependencies)
	}
}

func TestIncludeCannotReadRootConstant(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel":      "module(name = 'root')\nV = '1'\ninclude('//:deps.MODULE.bazel')\n",
		"deps.MODULE.bazel": "bazel_dep(name = 'beta', version = V)\n",
	})
	_, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel"))
	var unsupported *UnsupportedInputError
	if !errors.As(err, &unsupported) || unsupported.Attribute != "version" || unsupported.File != "deps.MODULE.bazel" {
		t.Fatalf("err = %v, want unsupported version in included file", err)
	}
}

func TestModuleDeclarationAfterEmptyInclude(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel":      "include('//:deps.MODULE.bazel')\nmodule(name = 'root')\n",
		"deps.MODULE.bazel": "# empty\n",
	})
	if _, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel")); err == nil {
		t.Fatal("accepted module declaration after include")
	}
}

func TestLocalOverrideRejectsMismatchedModuleName(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel":       "module(name = 'root')\nbazel_dep(name = 'local')\nlocal_path_override(module_name = 'local', path = 'local')\n",
		"local/MODULE.bazel": "module(name = 'other')\n",
	})
	_, err := resolveIncludeTree(t, dir)
	var bad *BadModuleError
	if !errors.As(err, &bad) {
		t.Fatalf("err = %v, want mismatched module name", err)
	}
}

func TestFileIncludesResolveComputedNamesAndGroupingParentheses(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel":             "ROOT = 'root'\n(module(name = ROOT))\nN = 'alpha'\nbazel_dep(name = N, version = '1.0')\n(include)(('//:deps.MODULE.bazel'), dev_dependency = (False))\n",
		"deps.MODULE.bazel":        "N = 'beta'\n(bazel_dep)(name = N, version = '1.0')\n(include('//nested:deps.MODULE.bazel'))\n",
		"nested/deps.MODULE.bazel": "N = 'gamma'\nbazel_dep(name = N, version = '1.0')\n",
	})
	info, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, dep := range info.Dependencies {
		names = append(names, dep.Name)
	}
	if !slices.Equal(names, []string{"alpha", "beta", "gamma"}) || info.Name != "root" {
		t.Fatalf("module = %q, dependencies = %v", info.Name, names)
	}
	list, err := resolveIncludeTree(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := resolvedCoordinates(list), []string{"alpha@1.0", "beta@1.0", "gamma@1.0"}; !slices.Equal(got, want) {
		t.Fatalf("resolved %v, want %v", got, want)
	}
}

func TestFileIncludeGroupingDoesNotAllowComputedLabelOrDevDependency(t *testing.T) {
	for _, tc := range []string{
		"L = '//:deps.MODULE.bazel'\n(include)(L)\n",
		"D = True\n(include)('//:deps.MODULE.bazel', dev_dependency = D)\n",
	} {
		dir := writeTree(t, map[string]string{
			"MODULE.bazel":      "module(name = 'root')\n" + tc,
			"deps.MODULE.bazel": "bazel_dep(name = 'alpha', version = '1.0')\n",
		})
		_, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel"))
		var bad *BadModuleError
		if !errors.As(err, &bad) || !strings.Contains(bad.Message, "MODULE.bazel:3:") {
			t.Fatalf("err = %v, want malformed include at line 3", err)
		}
	}
}

func TestFileIncludeExpansionLimits(t *testing.T) {
	for _, tc := range []struct {
		name, root, child string
	}{
		{"file bytes", "include('//:child.MODULE.bazel')\n", "#" + strings.Repeat("x", ast.DefaultIncludeFileBytes)},
		{"expansion count", strings.Repeat("include('//:child.MODULE.bazel')\n", ast.DefaultIncludeMaxFiles+1), "# empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{
				"MODULE.bazel":       "module(name = 'root')\n" + tc.root,
				"child.MODULE.bazel": tc.child,
			})
			_, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel"))
			if !errors.Is(err, ast.ErrIncludeLimit) {
				t.Fatalf("err = %v, want include limit", err)
			}
		})
	}
}

func TestSkippedParenthesizedDevInclude(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"MODULE.bazel": "module(name = 'root')\n(include)(('//:missing.MODULE.bazel'), dev_dependency = (True))\nbazel_dep(name = 'alpha', version = '1.0')\n",
	})
	list, err := resolveIncludeTree(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := resolvedCoordinates(list), []string{"alpha@1.0"}; !slices.Equal(got, want) {
		t.Fatalf("resolved %v, want %v", got, want)
	}
}
