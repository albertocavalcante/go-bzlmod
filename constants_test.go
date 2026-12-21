package gobzlmod

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// Bazel evaluates a MODULE.bazel as Starlark, so a name bound once at the top
// level to a literal is the literal wherever a directive uses it.
func TestTopLevelConstantsResolveInDirectives(t *testing.T) {
	src := `
VERSION = "1.2.3"
DEV = True
NOT_DEV = False
LEVEL = -1
REPO = None
NAME_A = "a"
PREFIX = "rules_"
NAME = PREFIX + "cc"
module(name = "m", version = VERSION)
bazel_dep(name = NAME, version = VERSION, dev_dependency = DEV)
bazel_dep(name = "x", version = "1", dev_dependency = NOT_DEV, max_compatibility_level = LEVEL)
bazel_dep(name = "y", version = "(" + VERSION + ")", repo_name = REPO)
bazel_dep(name = "z", version = "1." + "0")
multiple_version_override(module_name = "x", versions = [NAME_A, "b"])
`
	info, err := ParseModuleContent(src)
	if err != nil {
		t.Fatal(err)
	}
	if info.Version != "1.2.3" {
		t.Errorf("module version = %q", info.Version)
	}
	if len(info.Dependencies) != 3 || info.Dependencies[2].Version != "1.0" {
		t.Fatalf("dependencies = %+v", info.Dependencies)
	}
	if d := info.Dependencies[0]; d.Name != "rules_cc" || d.Version != "1.2.3" || !d.DevDependency {
		t.Errorf("first dep = %+v", d)
	}
	if d := info.Dependencies[1]; d.DevDependency || !d.MaxCompatibilityLevelSet || d.MaxCompatibilityLevel != -1 {
		t.Errorf("second dep = %+v", d)
	}
	if len(info.NodepDependencies) != 1 || info.NodepDependencies[0].Version != "(1.2.3)" {
		t.Errorf("nodep = %+v", info.NodepDependencies)
	}
	if got := info.Overrides[0].Versions; !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("override versions = %v", got)
	}
}

// Anything that is not a single, unconditional, earlier binding to a literal
// stays an error: guessing a dev_dependency would change the graph.
func TestUnresolvableConstantsStayUnsupported(t *testing.T) {
	for name, tc := range map[string]struct{ src, attr string }{
		"bound twice":      {"D = True\nD = False\nbazel_dep(name = 'a', version = '1', dev_dependency = D)\n", "dev_dependency"},
		"conditional":      {"if True:\n    D = True\nbazel_dep(name = 'a', version = '1', dev_dependency = D)\n", "dev_dependency"},
		"bound after use":  {"bazel_dep(name = 'a', version = '1', dev_dependency = D)\nD = True\n", "dev_dependency"},
		"from a call":      {"D = bool(1)\nbazel_dep(name = 'a', version = '1', dev_dependency = D)\n", "dev_dependency"},
		"loop variable":    {"V = '1'\nfor V in ['2']:\n    pass\nbazel_dep(name = 'a', version = V)\n", "version"},
		"augmented":        {"V = '1'\nV += '0'\nbazel_dep(name = 'a', version = V)\n", "version"},
		"comprehension":    {"V = '1'\nX = [V for V in ['2']]\nbazel_dep(name = 'a', version = V)\n", "version"},
		"function formal":  {"V = '1'\ndef f(V):\n    return V\nbazel_dep(name = 'a', version = V)\n", "version"},
		"loaded name":      {"load('//:x.bzl', 'V')\nbazel_dep(name = 'a', version = V)\n", "version"},
		"non-literal list": {"L = [x for x in ['1']]\nmultiple_version_override(module_name = 'a', versions = L)\n", "versions"},
		"string method":    {"V = '1'.upper()\nbazel_dep(name = 'a', version = V)\n", "version"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseRootModuleContent(tc.src)
			var u *UnsupportedInputError
			if !errors.As(err, &u) || u.Attribute != tc.attr {
				t.Fatalf("err = %v, want unsupported %s", err, tc.attr)
			}
		})
	}
}

// A computed module() version is no obstacle when the caller supplies the
// coordinate, which the registry path does.
func TestComputedModuleVersionWithKnownCoordinate(t *testing.T) {
	info, err := parseModuleWithRegistryVersion("MODULE.bazel", []byte("module(name = 'm', version = compute())\n"), "2.0")
	if err != nil || info.Version != "2.0" {
		t.Fatalf("info=%+v err=%v", info, err)
	}
}

// String formatting of constants is what MODULE.bazel files use to build a
// version out of a shared one.
func TestFormattedConstantsResolve(t *testing.T) {
	src := `
PROTOBUF = "29.3"
LEVEL = 2
module(name = "m", version = "1")
bazel_dep(name = "a", version = "5.3.0-{}".format(PROTOBUF))
bazel_dep(name = "b", version = "%s-%d" % (PROTOBUF, LEVEL))
bazel_dep(name = "c", version = "v%s" % PROTOBUF)
bazel_dep(name = "d", version = "{}.{}".format("1", LEVEL))
`
	info, err := ParseModuleContent(src)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range info.Dependencies {
		got = append(got, d.Version)
	}
	if want := []string{"5.3.0-29.3", "29.3-2", "v29.3", "1.2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("versions = %v, want %v", got, want)
	}
	for _, bad := range []string{
		`"{}-{}".format(PROTOBUF)`, `"%s-%s" % PROTOBUF`, `"{x}".format(x = PROTOBUF)`, `"%d" % PROTOBUF`, `"%s" % unknown`,
	} {
		_, err := ParseModuleContent("PROTOBUF = '1'\nmodule(name = 'm')\nbazel_dep(name = 'a', version = " + bad + ")\n")
		var u *UnsupportedInputError
		if !errors.As(err, &u) {
			t.Errorf("%s: err = %v, want unsupported input", bad, err)
		}
	}
}

// The registry's coordinate is authoritative, so a module whose own version
// is computed still parses when it is supplied.
func TestParseRegistryModuleContentIgnoresAComputedModuleVersion(t *testing.T) {
	src := "V = fetch()\nmodule(name = 'm', version = V if True else '1')\nbazel_dep(name = 'a', version = '1')\n"
	if _, err := ParseModuleContent(src); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("without a coordinate: err = %v, want unsupported", err)
	}
	info, err := ParseRegistryModuleContent(src, "2.0")
	if err != nil || info.Name != "m" || info.Version != "2.0" || len(info.Dependencies) != 1 {
		t.Fatalf("info=%+v err=%v", info, err)
	}
}

// A name bound to a list is never resolved: the list may change after the
// binding, and a stale value would be returned as if it were final.
func TestNamesBoundToListsAreNotResolved(t *testing.T) {
	for name, src := range map[string]string{
		"append":            "L = ['1']\nL.append('2')\n",
		"index assignment":  "L = ['1']\nL[0] = '9'\n",
		"pop":               "L = ['1', '2']\nL.pop()\n",
		"nested mutation":   "L = ['1']\nK = [L, 'x']\nK[0].extend(['2'])\n",
		"never mutated too": "L = ['1']\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseRootModuleContent(src + "multiple_version_override(module_name = 'a', versions = L)\n")
			var u *UnsupportedInputError
			if !errors.As(err, &u) || u.Attribute != "versions" {
				t.Fatalf("err = %v, want unsupported versions", err)
			}
		})
	}
	info, err := ParseRootModuleContent("S = '1'\nmultiple_version_override(module_name = 'a', versions = [S, '2'])\n")
	if err != nil || !reflect.DeepEqual(info.Overrides[0].Versions, []string{"1", "2"}) {
		t.Fatalf("literal list with a constant element: info=%+v err=%v", info, err)
	}
}

// Integers are formatted as Starlark prints them, not copied from the source.
func TestFormattedIntegersAreDecimal(t *testing.T) {
	info, err := ParseRootModuleContent("bazel_dep(name = 'a', version = '1.%s' % 0x10)\nbazel_dep(name = 'b', version = '{}'.format(0o10))\nbazel_dep(name = 'c', version = '%d' % 7)\n")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range info.Dependencies {
		got = append(got, d.Version)
	}
	if want := []string{"1.16", "8", "7"}; !reflect.DeepEqual(got, want) {
		t.Errorf("versions = %v, want %v", got, want)
	}
	for _, bad := range []string{"010", "1_0", "99999999999999999999"} {
		if _, err := ParseRootModuleContent("bazel_dep(name = 'a', version = '%s' % " + bad + ")\n"); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: err = %v, want unsupported", bad, err)
		}
	}
}

// A small file must not be able to make the parser build a huge string.
func TestStringGrowthIsBounded(t *testing.T) {
	var doubling strings.Builder
	doubling.WriteString("X0 = 'ab'\n")
	for i := 1; i <= 24; i++ {
		fmt.Fprintf(&doubling, "X%d = X%d + X%d\n", i, i-1, i-1)
	}
	big := strings.Repeat("a", 3000)
	for name, src := range map[string]string{
		"concatenation": doubling.String() + "bazel_dep(name = 'a', version = X24)\n",
		"format":        "X = '" + big + "'\nbazel_dep(name = 'a', version = '{}{}'.format(X, X))\n",
		"percent":       "X = '" + big + "'\nbazel_dep(name = 'a', version = '%s%s' % (X, X))\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseRootModuleContent(src)
			if !errors.Is(err, errors.ErrUnsupported) {
				t.Fatalf("err = %v, want unsupported", err)
			}
		})
	}
	// Under the cap still resolves.
	if _, err := ParseRootModuleContent("X = '" + strings.Repeat("a", 2000) + "'\nbazel_dep(name = 'a', version = X + X)\n"); err != nil {
		t.Errorf("4000 bytes: %v", err)
	}
}

// Behavior of the formatters at their edges, each of which Starlark treats
// differently from a naive reading.
func TestFormatEdges(t *testing.T) {
	info, err := ParseRootModuleContent("bazel_dep(name = 'a', version = '{{}}{}'.format('x'))\nbazel_dep(name = 'b', version = '100%% %s' % 'x')\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Dependencies[0].Version; got != "{}x" {
		t.Errorf("escaped braces: %q", got)
	}
	if got := info.Dependencies[1].Version; got != "100% x" {
		t.Errorf("escaped percent: %q", got)
	}
	for _, bad := range []string{`"a".format("b")`, `"a" % ("b",)`, `"%s" % ("a", "b")`, `"{}".format("a", "b")`, `"{".format()`} {
		_, err := ParseRootModuleContent("bazel_dep(name = 'a', version = " + bad + ")\n")
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: err = %v, want unsupported", bad, err)
		}
	}
	// Tuple binding is not a single-name binding.
	_, err = ParseRootModuleContent("A, B = '1', '2'\nbazel_dep(name = 'a', version = A)\n")
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("tuple binding: err = %v, want unsupported", err)
	}
}

// An error about a resolved name points at where the name is used.
func TestPositionIsTheUseNotTheBinding(t *testing.T) {
	_, err := ParseRootModuleContent("V = None\n\nbazel_dep(name = 'a', version = V)\n")
	var u *UnsupportedInputError
	if !errors.As(err, &u) || u.Line != 3 || u.Column != 33 {
		t.Fatalf("err = %v, want line 3, column 33", err)
	}
}

// An error from an included file names that file, because its line numbers
// are its own.
func TestUnsupportedInputInAnIncludedFileNamesTheFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("MODULE.bazel", "module(name = 'm', version = '1')\n\n\ninclude('//:deps.MODULE.bazel')\n")
	write("deps.MODULE.bazel", "bazel_dep(name = 'a', version = 'x'.upper())\n")
	_, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel"))
	var u *UnsupportedInputError
	if !errors.As(err, &u) {
		t.Fatalf("err = %v, want unsupported input", err)
	}
	if u.File != "deps.MODULE.bazel" || u.Line != 1 || !strings.Contains(u.Error(), "deps.MODULE.bazel") {
		t.Errorf("File=%q Line=%d err=%v", u.File, u.Line, u)
	}
}

// Bazel ignores a registry module's dev dependencies and its overrides, so a
// comprehension that declares only those changes nothing in a registry
// module; in a root module it stays unsupported.
func TestRegistryModuleIgnoresDevOnlyComprehensions(t *testing.T) {
	src := `
module(name = "m", version = "1")
bazel_dep(name = "real", version = "1")
[
    [
        bazel_dep(name = "nested_%s" % folder, version = "0.0.0", dev_dependency = True),
        local_path_override(module_name = "nested_%s" % folder, path = folder),
    ]
    for folder in ["a", "b"]
]
[
    (
        bazel_dep(name = name, dev_dependency = True),
        local_path_override(module_name = name, path = path),
    )
    for name, path in [("x", "p")]
]
`
	info, err := ParseRegistryModuleContent(src, "1")
	if err != nil || len(info.Dependencies) != 1 || info.Dependencies[0].Name != "real" {
		t.Fatalf("registry: info=%+v err=%v", info, err)
	}
	if _, err := ParseRootModuleContent(src); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("root: err = %v, want unsupported", err)
	}
	for name, body := range map[string]string{
		"not dev":          `[bazel_dep(name = n, version = "1") for n in ["a"]]`,
		"dev is False":     `[bazel_dep(name = n, version = "1", dev_dependency = False) for n in ["a"]]`,
		"dev is computed":  `[bazel_dep(name = n, version = "1", dev_dependency = d) for n in ["a"] for d in [True]]`,
		"something else":   `[[bazel_dep(name = n, version = "1", dev_dependency = True), register_toolchains(n)] for n in ["a"]]`,
		"mixed with a dep": `[[bazel_dep(name = n, version = "1", dev_dependency = True), bazel_dep(name = "q", version = "1")] for n in ["a"]]`,
	} {
		_, err := ParseRegistryModuleContent("module(name = 'm', version = '1')\n"+body+"\n", "1")
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: err = %v, want unsupported", name, err)
		}
	}
}

func TestParseRegistryModuleContentNeedsAVersion(t *testing.T) {
	if _, err := ParseRegistryModuleContent("module(name = 'm', version = '1')\n", ""); err == nil {
		t.Fatal("an empty version was accepted")
	}
}

// Resolution covers every argument of every top-level statement, not only the
// keywords of the directives that select versions, so a reader of the tree
// sees the values Bazel sees.
func TestResolvedSyntaxCoversPositionalAndTagArguments(t *testing.T) {
	src := `
REPO = "my_repo"
TC = "//:toolchain"
DEV = True
NAME = "tag_name"
ext = use_extension("//:e.bzl", "e", dev_dependency = DEV)
ext.tag(name = NAME + "_1", labels = [NAME, "x"])
use_repo(ext, REPO, "other")
use_repo(use_extension("//:f.bzl", "f", dev_dependency = DEV), REPO)
register_toolchains(TC, "//:other")
[register_toolchains(TC + n) for n in ["a"]]
`
	f, err := ResolvedSyntax("MODULE.bazel", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, stmt := range f.Stmt {
		out = append(out, build.FormatString(stmt))
	}
	// Layout is the formatter's; compare without whitespace and trailing commas.
	text := strings.NewReplacer(",)", ")", ",]", "]").Replace(strings.NewReplacer(" ", "", "\n", "").Replace(strings.Join(out[4:], "\n")))
	for _, want := range []string{
		`dev_dependency=True`, `name="tag_name_1"`, `labels=["tag_name","x"]`,
		`use_repo(ext,"my_repo","other")`, `"f",dev_dependency=True),"my_repo")`,
		`register_toolchains("//:toolchain","//:other")`, `register_toolchains("//:toolchain"+n)`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("resolved tree lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "DEV") || strings.Contains(text, "NAME") || strings.Contains(text, "REPO") || strings.Contains(text, "TC") {
		t.Errorf("an unresolved name remains:\n%s", text)
	}
}

// The registry tree has what Bazel ignores in a registry module taken out,
// and the root tree does not.
func TestResolvedRegistrySyntaxDropsWhatBazelIgnores(t *testing.T) {
	src := "DEV = True\nbazel_dep(name = 'a', version = '1')\n[bazel_dep(name = n, version = '1', dev_dependency = DEV) for n in ['x']]\ninclude('//:dev.MODULE.bazel', dev_dependency = True)\n"
	reg, err := ResolvedRegistrySyntax("MODULE.bazel", []byte(src), "1")
	if err != nil {
		t.Fatal(err)
	}
	root, err := ResolvedSyntax("MODULE.bazel", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.Stmt) != 2 || len(root.Stmt) != 4 {
		t.Errorf("statements: registry %d (want 2), root %d (want 4)", len(reg.Stmt), len(root.Stmt))
	}
	if _, err := ResolvedRegistrySyntax("MODULE.bazel", []byte(src), ""); err == nil {
		t.Error("an empty version was accepted")
	}
	var bad *BadModuleError
	if _, err := ResolvedRegistrySyntax("MODULE.bazel", []byte("include('//:x.MODULE.bazel')\n"), "1"); !errors.As(err, &bad) {
		t.Errorf("non-dev include: err = %v, want *BadModuleError", err)
	}
}

// Resolution looks at each node once: a deeply nested argument costs time in
// proportion to its size, not to its size times its depth.
func TestResolutionIsLinearInNesting(t *testing.T) {
	const depth = 12000
	for name, src := range map[string]string{
		"lists":   "ext = use_extension('//:e.bzl', 'e')\next.t(l = " + strings.Repeat("[", depth) + "compute()" + strings.Repeat("]", depth) + ")\n",
		"formats": "bazel_dep(name = 'a', version = " + strings.Repeat("'{}'.format(", depth) + "compute()" + strings.Repeat(")", depth) + ")\n",
	} {
		t.Run(name, func(t *testing.T) {
			// The buildtools parser has its own cost for deeply nested syntax.
			// Exercise the constant-folding complexity independently of parsing.
			parseStart := time.Now()
			f, err := build.ParseModule("MODULE.bazel", []byte(src))
			if err != nil {
				t.Skipf("the parser refuses this depth: %v", err)
			}
			t.Logf("parsed depth %d in %v", depth, time.Since(parseStart))
			start := time.Now()
			resolveTopLevelConstants(f)
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("constant resolution took %v for depth %d, want linear time", d, depth)
			} else {
				t.Logf("resolved depth %d in %v", depth, d)
			}
		})
	}
}

// The text built while resolving is bounded for the whole file, not only per
// string: past the budget names are left as they are.
func TestResolvedTextIsBoundedPerFile(t *testing.T) {
	n := strings.Repeat("a", 2000)
	src := "N = '" + n + "'\nmultiple_version_override(module_name = 'a', versions = [" + strings.TrimSuffix(strings.Repeat("N + N, ", 2000), ", ") + "])\n"
	f, err := ResolvedSyntax("MODULE.bazel", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	built, left := 0, 0
	build.Walk(f.Stmt[1], func(x build.Expr, _ []build.Expr) {
		switch x := x.(type) {
		case *build.StringExpr:
			if len(x.Value) == 4000 { // a sum that was resolved
				built += len(x.Value)
			}
		case *build.BinaryExpr:
			left++
		}
	})
	if built > maxResolvedBytes || left == 0 {
		t.Errorf("built %d bytes of text and left %d sums unresolved; want at most %d bytes and some left", built, left, maxResolvedBytes)
	}
}

// A resolved value ends where the name it replaces does.
func TestResolvedValueSpansTheUse(t *testing.T) {
	f, err := ResolvedSyntax("MODULE.bazel", []byte("V = 'abcdef'\nbazel_dep(name = 'a', version = V)\n"))
	if err != nil {
		t.Fatal(err)
	}
	version := f.Stmt[1].(*build.CallExpr).List[1].(*build.AssignExpr).RHS
	start, end := version.Span()
	if start.Line != 2 || end.Line != 2 || end.LineRune-start.LineRune != 1 {
		t.Errorf("span = %v..%v, want the one-character name V", start, end)
	}
}

// A comprehension is only ignorable when it declares nothing else: a
// directive anywhere else in it, in a clause or an argument, may declare a
// real dependency.
func TestRegistryComprehensionWithAHiddenDirectiveIsKept(t *testing.T) {
	for name, comp := range map[string]string{
		"in the iterable": `[bazel_dep(name = "t", version = "1", dev_dependency = True) for x in [bazel_dep(name = "real", version = "1")]]`,
		"in an argument":  `[bazel_dep(name = "t", version = "1", dev_dependency = True, repo_name = bazel_dep(name = "real", version = "1")) for x in [1]]`,
		"in a condition":  `[bazel_dep(name = "t", version = "1", dev_dependency = True) for x in [1] if bazel_dep(name = "real", version = "1")]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseRegistryModuleContent("module(name = 'm', version = '1')\n"+comp+"\n", "1")
			if !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("err = %v, want unsupported: the comprehension may declare a real dependency", err)
			}
		})
	}
}

// Bazel's syntax check wants include() to have a string literal label and the
// identifier True or False, so a name there is not resolved, in any mode.
func TestIncludeArgumentsAreNotResolved(t *testing.T) {
	const src = "D = True\nL = \"//:x.MODULE.bazel\"\ninclude(L, dev_dependency = D)\n"
	if _, err := ParseRegistryModuleContent("module(name = 'm', version = '1')\n"+src, "1"); err == nil || errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("registry: err = %v, want a bad module error", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "MODULE.bazel"), []byte("module(name = 'm', version = '1')\n"+src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.MODULE.bazel"), []byte("bazel_dep(name = 'a', version = '1')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseModuleFile(filepath.Join(dir, "MODULE.bazel")); err == nil {
		t.Error("root: include with names was accepted")
	}
}

// A literal longer than maxConstantLen is not a constant, and every use of a
// constant counts against the file's budget, so a small file cannot make a
// large result by using one value many times.
func TestResolutionOutputIsBounded(t *testing.T) {
	big := strings.Repeat("x", 300_000)
	var b strings.Builder
	fmt.Fprintf(&b, "N = %q\n", big)
	for range 1000 {
		b.WriteString("bazel_dep(name = 'a', version = N)\n")
	}
	f, err := ResolvedSyntax("MODULE.bazel", []byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(resolvedText(f)); n > 2*maxResolvedBytes {
		t.Errorf("resolved file holds %d bytes of strings", n)
	}

	b.Reset()
	b.WriteString("N = '" + strings.Repeat("y", 3000) + "'\n")
	for range 2000 {
		b.WriteString("bazel_dep(name = 'a', version = N)\n")
	}
	f, err = ResolvedSyntax("MODULE.bazel", []byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(resolvedText(f)); n > 2*maxResolvedBytes+10_000 {
		t.Errorf("repeated use made %d bytes", n)
	}

	// A long integer is bounded like a long string.
	for _, sign := range []string{"", "-"} {
		digits := sign + strings.Repeat("9", 300_000)
		b.Reset()
		fmt.Fprintf(&b, "N = %s\n", digits)
		for range 1000 {
			b.WriteString("bazel_dep(name = 'a', version = N, max_compatibility_level = N)\n")
		}
		f, err := ResolvedSyntax("MODULE.bazel", []byte(b.String()))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(build.Format(f)), "9"); n > 2*maxResolvedBytes+300_000 {
			t.Errorf("integer %q: %d digits in the resolved file", sign, n)
		}
	}

	// The time is compared with the same file with a short N, so that a busy
	// machine does not fail the test.
	run := func(expr string, literal func(int) string, n int) time.Duration {
		var b strings.Builder
		fmt.Fprintf(&b, "N = %s\n", literal(n))
		for range 20_000 {
			b.WriteString("bazel_dep(name = 'a', version = " + expr + ")\n")
		}
		start := time.Now()
		if _, err := ResolvedSyntax("MODULE.bazel", []byte(b.String())); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	text := func(n int) string { return strconv.Quote(strings.Repeat("x", n)) }
	integer := func(n int) string { return strings.Repeat("9", n) }
	negative := func(n int) string { return "-" + strings.Repeat("9", n) }
	for _, tc := range []struct {
		expr    string
		literal func(int) string
	}{
		{`"{}".format(N)`, text}, {`"%s" % N`, text}, {`"%s" % N`, integer}, {`"%s" % N`, negative}, {`"%d" % N`, integer},
	} {
		short, long := run(tc.expr, tc.literal, 10), run(tc.expr, tc.literal, 300_000)
		if long > 3*short+time.Second {
			t.Errorf("%s repeated took %v with a long N, %v with a short one", tc.expr, long, short)
		}
	}
}

// resolvedText is the total length of the string literals in f.
func resolvedText(f *build.File) string {
	var b strings.Builder
	build.Walk(f, func(x build.Expr, _ []build.Expr) {
		if s, ok := x.(*build.StringExpr); ok {
			b.WriteString(s.Value)
		}
	})
	return b.String()
}

func TestRegistryConstantResolutionUsesOneBudget(t *testing.T) {
	src := "module(name = 'm')\nV = '" + strings.Repeat("1", 2000) + "'\n" +
		strings.Repeat("bazel_dep(name = 'a', version = V)\n", 600)
	_, err := ParseRegistryModuleContent(src, "1")
	var unsupported *UnsupportedInputError
	if !errors.As(err, &unsupported) || unsupported.Attribute != "version" {
		t.Fatalf("err = %v, want unresolved version after the constant budget is exhausted", err)
	}
}
