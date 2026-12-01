package graph

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func pathStrings(paths [][]ModuleKey) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		keys := make([]string, len(p))
		for i, k := range p {
			keys[i] = k.String()
		}
		out = append(out, strings.Join(keys, " "))
	}
	return out
}

func key(name string) ModuleKey { return ModuleKey{Name: name, Version: "1.0"} }

func TestGraph_AllPathsLimit(t *testing.T) {
	// root -> c, b, a (declared out of order); a -> d; b -> d; c -> x -> d;
	// d -> root closes a cycle that simple paths must not follow.
	root, a, b, c, d, x, lone := key("root"), key("a"), key("b"), key("c"), key("d"), key("x"), key("lone")
	g := Build(root, []SimpleModule{
		{Name: "root", Version: "1.0", Dependencies: []ModuleKey{c, b, a}},
		{Name: "a", Version: "1.0", Dependencies: []ModuleKey{d}},
		{Name: "b", Version: "1.0", Dependencies: []ModuleKey{d}},
		{Name: "c", Version: "1.0", Dependencies: []ModuleKey{x}},
		{Name: "x", Version: "1.0", Dependencies: []ModuleKey{d}},
		{Name: "d", Version: "1.0", Dependencies: []ModuleKey{root}},
		{Name: "lone", Version: "1.0"},
	})
	all := []string{"root@1.0 a@1.0 d@1.0", "root@1.0 b@1.0 d@1.0", "root@1.0 c@1.0 x@1.0 d@1.0"}

	tests := []struct {
		name         string
		from, to     ModuleKey
		limit        int
		want         []string
		wantComplete bool
	}{
		{"every path, shortest first then lexical", root, d, 10, all, true},
		{"limit equal to the number of paths", root, d, 3, all, true},
		{"limit below the number of paths", root, d, 2, all[:2], false},
		{"limit below 1 counts as 1", root, d, 0, all[:1], false},
		{"no path", root, lone, 5, []string{}, true},
		{"module not in the graph", root, key("missing"), 5, []string{}, true},
		{"same module", a, a, 5, []string{"a@1.0"}, true},
		{"cycle is not followed", d, x, 5, []string{"d@1.0 root@1.0 c@1.0 x@1.0"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paths, complete := g.AllPathsLimit(tt.from, tt.to, tt.limit)
			if got := pathStrings(paths); !reflect.DeepEqual(got, tt.want) || complete != tt.wantComplete {
				t.Errorf("AllPathsLimit(%s, %s, %d) = %q, %v; want %q, %v", tt.from, tt.to, tt.limit, got, complete, tt.want, tt.wantComplete)
			}
		})
	}
}

func TestGraph_AllPathsLimitMatchesAllPaths(t *testing.T) {
	g := createTestGraph()
	c := ModuleKey{Name: "c", Version: "2.0.0"}
	want := pathStrings(g.AllPaths(g.Root, c))
	slices.SortFunc(want, func(x, y string) int { return strings.Compare(x, y) })
	got, complete := g.AllPathsLimit(g.Root, c, 100)
	if !reflect.DeepEqual(pathStrings(got), want) || !complete {
		t.Errorf("AllPathsLimit = %q, %v; want %q, true", pathStrings(got), complete, want)
	}
}

// A chain of 30 diamonds has 2^30 simple paths; a bounded query must still
// return at once.
func TestGraph_AllPathsLimitStopsEarly(t *testing.T) {
	const diamonds = 30
	modules := []SimpleModule{}
	join := func(i int) ModuleKey { return ModuleKey{Name: fmt.Sprintf("j%02d", i), Version: "1.0"} }
	for i := range diamonds {
		left := ModuleKey{Name: fmt.Sprintf("l%02d", i), Version: "1.0"}
		right := ModuleKey{Name: fmt.Sprintf("r%02d", i), Version: "1.0"}
		modules = append(modules,
			SimpleModule{Name: join(i).Name, Version: "1.0", Dependencies: []ModuleKey{left, right}},
			SimpleModule{Name: left.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
			SimpleModule{Name: right.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
		)
	}
	modules = append(modules, SimpleModule{Name: join(diamonds).Name, Version: "1.0"})
	g := Build(join(0), modules)

	paths, complete := g.AllPathsLimit(join(0), join(diamonds), 3)
	if len(paths) != 3 || complete {
		t.Fatalf("got %d paths, complete=%v; want 3, false", len(paths), complete)
	}
	if first := pathStrings(paths)[0]; !strings.HasPrefix(first, "j00@1.0 l00@1.0 j01@1.0 l01@1.0") {
		t.Errorf("first path %q is not the lexically smallest", first)
	}
}
