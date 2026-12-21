package gobzlmod

import (
	"errors"
	"reflect"
	"testing"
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
NAMES = ["a", "b"]
PREFIX = "rules_"
NAME = PREFIX + "cc"
module(name = "m", version = VERSION)
bazel_dep(name = NAME, version = VERSION, dev_dependency = DEV)
bazel_dep(name = "x", version = "1", dev_dependency = NOT_DEV, max_compatibility_level = LEVEL)
bazel_dep(name = "y", version = "(" + VERSION + ")", repo_name = REPO)
bazel_dep(name = "z", version = "1." + "0")
multiple_version_override(module_name = "x", versions = NAMES)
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
