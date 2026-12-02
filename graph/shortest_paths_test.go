package graph

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestGraph_ShortestPaths(t *testing.T) {
	// root -> c, b, a (declared out of order); a -> d twice; b -> d;
	// c -> x -> d is longer; d -> root closes a cycle. root also reaches t
	// through v@1.10 and v@1.9, which Bazel orders 1.9 first.
	root, a, b, c, d, x, lone, tgt := key("root"), key("a"), key("b"), key("c"), key("d"), key("x"), key("lone"), key("t")
	v9, v10 := ModuleKey{Name: "v", Version: "1.9"}, ModuleKey{Name: "v", Version: "1.10"}
	g := Build(root, []SimpleModule{
		{Name: "root", Version: "1.0", Dependencies: []ModuleKey{c, b, a, v10, v9}},
		{Name: "a", Version: "1.0", Dependencies: []ModuleKey{d, d}},
		{Name: "b", Version: "1.0", Dependencies: []ModuleKey{d}},
		{Name: "c", Version: "1.0", Dependencies: []ModuleKey{x}},
		{Name: "x", Version: "1.0", Dependencies: []ModuleKey{d}},
		{Name: "d", Version: "1.0", Dependencies: []ModuleKey{root}},
		{Name: "v", Version: "1.10", Dependencies: []ModuleKey{tgt}},
		{Name: "v", Version: "1.9", Dependencies: []ModuleKey{tgt}},
		{Name: "t", Version: "1.0"},
		{Name: "lone", Version: "1.0"},
	})
	toD := []string{"root@1.0 a@1.0 d@1.0", "root@1.0 b@1.0 d@1.0"}

	tests := []struct {
		name         string
		from, to     ModuleKey
		limit        int
		want         []string
		wantComplete bool
	}{
		{"shortest only, lexical, duplicate edge once", root, d, 10, toD, true},
		{"limit equal to the number of paths", root, d, 2, toD, true},
		{"limit below the number of paths", root, d, 1, toD[:1], false},
		{"limit below 1 returns all", root, d, 0, toD, true},
		{"negative limit returns all", root, d, -1, toD, true},
		{"Bazel version order", root, tgt, 0, []string{"root@1.0 v@1.9 t@1.0", "root@1.0 v@1.10 t@1.0"}, true},
		{"limit keeps the first by version order", root, tgt, 1, []string{"root@1.0 v@1.9 t@1.0"}, false},
		{"no path", root, lone, 5, []string{}, true},
		{"module not in the graph", root, key("missing"), 5, []string{}, true},
		{"same module", a, a, 5, []string{"a@1.0"}, true},
		{"cycle back to the root", d, x, 0, []string{"d@1.0 root@1.0 c@1.0 x@1.0"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paths, complete := g.ShortestPaths(tt.from, tt.to, tt.limit)
			if got := pathStrings(paths); !reflect.DeepEqual(got, tt.want) || complete != tt.wantComplete {
				t.Errorf("ShortestPaths(%s, %s, %d) = %q, %v; want %q, %v", tt.from, tt.to, tt.limit, got, complete, tt.want, tt.wantComplete)
			}
		})
	}
}

// A chain of 30 diamonds has 2^30 shortest paths; a bounded query returns
// at once, with the lexically first paths.
func TestGraph_ShortestPathsStopsEarly(t *testing.T) {
	const diamonds = 30
	modules := []SimpleModule{}
	join := func(i int) ModuleKey { return ModuleKey{Name: fmt.Sprintf("j%02d", i), Version: "1.0"} }
	for i := range diamonds {
		left := ModuleKey{Name: fmt.Sprintf("l%02d", i), Version: "1.0"}
		right := ModuleKey{Name: fmt.Sprintf("r%02d", i), Version: "1.0"}
		modules = append(modules,
			SimpleModule{Name: join(i).Name, Version: "1.0", Dependencies: []ModuleKey{right, left}},
			SimpleModule{Name: left.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
			SimpleModule{Name: right.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
		)
	}
	modules = append(modules, SimpleModule{Name: join(diamonds).Name, Version: "1.0"})
	g := Build(join(0), modules)

	paths, complete := g.ShortestPaths(join(0), join(diamonds), 3)

	if len(paths) != 3 || complete {
		t.Fatalf("got %d paths, complete %v; want 3, false", len(paths), complete)
	}
	if got := pathStrings(paths)[2]; !strings.HasSuffix(got, "j28@1.0 r28@1.0 j29@1.0 l29@1.0 j30@1.0") {
		t.Errorf("third path = %s; want the lexical third, ending r28 then l29", got)
	}
}

// compareKeys stays a total order with a version Bazel cannot parse: it comes
// after the parseable ones, so every input order sorts the same way.
func TestCompareKeysIsTotal(t *testing.T) {
	keys := []ModuleKey{{Name: "x", Version: "1.10"}, {Name: "x", Version: "1.5!"}, {Name: "x", Version: "1.9"}}
	want := []ModuleKey{keys[2], keys[0], keys[1]}
	for _, perm := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		got := []ModuleKey{keys[perm[0]], keys[perm[1]], keys[perm[2]]}
		slices.SortFunc(got, compareKeys)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("sorting %v gave %v; want %v", perm, got, want)
		}
	}
	for _, a := range keys {
		for _, b := range keys {
			if compareKeys(a, b) != -compareKeys(b, a) {
				t.Errorf("compareKeys(%s, %s) = %d but compareKeys(%s, %s) = %d", a, b, compareKeys(a, b), b, a, compareKeys(b, a))
			}
		}
	}
}
