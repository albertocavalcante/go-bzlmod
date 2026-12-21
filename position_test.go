package gobzlmod

import (
	"errors"
	"strings"
	"testing"
)

// The error says where the construct is, so a caller need not parse the file
// a second time to find it.
func TestUnsupportedInputErrorHasAPosition(t *testing.T) {
	src := "module(name = 'm')\n\nV = f()\nbazel_dep(name = 'a', version = '1')\nbazel_dep(name = 'b',\n    version = V)\ninclude('//:x')\n"
	_, err := ParseRootModuleContent(src)
	var u *UnsupportedInputError
	if !errors.As(err, &u) || u.Attribute != "version" || u.Line != 6 || u.Column != 15 {
		t.Errorf("version: %+v err=%v, want line 6 column 15", u, err)
	}
	if !strings.Contains(err.Error(), "line 6, column 15") {
		t.Errorf("message %q does not say where", err)
	}
	_, err = ParseRootModuleContent("module(name = 'm')\n\ninclude('//:x')\n")
	if !errors.As(err, &u) || u.Directive != "include" || u.Line != 3 || u.Column != 1 {
		t.Errorf("include: %+v err=%v, want line 3 column 1", u, err)
	}
	_, err = ParseRootModuleContent("module(name = 'm')\nx = bazel_dep\n")
	if !errors.As(err, &u) || u.Directive != "bazel_dep" || u.Line != 2 || u.Column != 5 {
		t.Errorf("alias: %+v err=%v, want line 2 column 5", u, err)
	}
}
