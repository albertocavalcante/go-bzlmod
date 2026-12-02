package graph

import (
	"fmt"
	"math/rand/v2"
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

// Back edges to the first join make every deep prefix look one step from
// the target, though the only simple path is the direct edge: a search that
// ignores the nodes already on a path explores 2^30 dead ends.
func TestGraph_AllPathsLimitCyclicDeadEnds(t *testing.T) {
	const diamonds = 30
	join := func(i int) ModuleKey { return ModuleKey{Name: fmt.Sprintf("j%02d", i), Version: "1.0"} }
	target := ModuleKey{Name: "target", Version: "1.0"}
	modules := []SimpleModule{{Name: "target", Version: "1.0"}}
	for i := range diamonds + 1 {
		deps := []ModuleKey{join(0)}
		if i == 0 {
			deps = []ModuleKey{target}
		}
		if i < diamonds {
			left := ModuleKey{Name: fmt.Sprintf("l%02d", i), Version: "1.0"}
			right := ModuleKey{Name: fmt.Sprintf("r%02d", i), Version: "1.0"}
			deps = append(deps, left, right)
			modules = append(modules,
				SimpleModule{Name: left.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
				SimpleModule{Name: right.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
			)
		}
		modules = append(modules, SimpleModule{Name: join(i).Name, Version: "1.0", Dependencies: deps})
	}
	g := Build(join(0), modules)

	paths, complete := g.AllPathsLimit(join(0), target, 1)
	if got := pathStrings(paths); !reflect.DeepEqual(got, []string{"j00@1.0 target@1.0"}) || !complete {
		t.Errorf("AllPathsLimit = %q, %v; want [j00@1.0 target@1.0], true", got, complete)
	}
	paths, complete = g.AllPathsLimit(join(0), join(diamonds), 3)
	if len(paths) != 3 || complete {
		t.Errorf("got %d paths, complete=%v; want 3, false", len(paths), complete)
	}
}

// AllPathsLimit agrees with AllPaths, sorted by length then key, on random
// graphs with and without cycles, for limits below, at and above the number
// of paths.
func TestGraph_AllPathsLimitRandomGraphs(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for trial := range 2000 {
		n := 2 + rng.IntN(7)
		keys := make([]ModuleKey, n)
		for i := range keys {
			keys[i] = ModuleKey{Name: fmt.Sprintf("m%d", i), Version: "1.0"}
		}
		cyclic := trial%2 == 1
		modules := make([]SimpleModule, n)
		for i := range keys {
			modules[i] = SimpleModule{Name: keys[i].Name, Version: "1.0"}
			for j := range keys {
				if (j > i || (cyclic && j != i)) && rng.IntN(3) == 0 {
					modules[i].Dependencies = append(modules[i].Dependencies, keys[j])
				}
			}
		}
		g := Build(keys[0], modules)
		from, to := keys[rng.IntN(n)], keys[rng.IntN(n)]
		want := g.AllPaths(from, to)
		slices.SortFunc(want, comparePaths)
		for _, limit := range []int{1, len(want), len(want) + 1} {
			got, complete := g.AllPathsLimit(from, to, limit)
			wantPaths := want
			if len(wantPaths) > max(limit, 1) {
				wantPaths = wantPaths[:max(limit, 1)]
			}
			wantComplete := len(want) <= max(limit, 1)
			if !reflect.DeepEqual(pathStrings(got), pathStrings(wantPaths)) || complete != wantComplete {
				t.Fatalf("trial %d (%v, %s -> %s, limit %d): got %q, %v; want %q, %v",
					trial, modules, from, to, limit, pathStrings(got), complete, pathStrings(wantPaths), wantComplete)
			}
		}
	}
}

func TestGraph_AllPathsLimitDuplicateEdges(t *testing.T) {
	root, a := key("root"), key("a")
	g := Build(root, []SimpleModule{
		{Name: "root", Version: "1.0", Dependencies: []ModuleKey{a, a}},
		{Name: "a", Version: "1.0"},
	})
	paths, complete := g.AllPathsLimit(root, a, 5)
	if got := pathStrings(paths); !reflect.DeepEqual(got, []string{"root@1.0 a@1.0"}) || !complete {
		t.Errorf("AllPathsLimit = %q, %v; want one path", got, complete)
	}
}

// Paths of one length follow Bazel's version order, so a limit keeps
// v@1.9's path before v@1.10's, where string order would put 1.10 first.
func TestGraph_AllPathsLimitOrdersVersionsAsBazel(t *testing.T) {
	root, tgt := key("root"), key("t")
	v9, v10 := ModuleKey{Name: "v", Version: "1.9"}, ModuleKey{Name: "v", Version: "1.10"}
	g := Build(root, []SimpleModule{
		{Name: "root", Version: "1.0", Dependencies: []ModuleKey{v10, v9}},
		{Name: "v", Version: "1.10", Dependencies: []ModuleKey{tgt}},
		{Name: "v", Version: "1.9", Dependencies: []ModuleKey{tgt}},
		{Name: "t", Version: "1.0"},
	})

	paths, complete := g.AllPathsLimit(root, tgt, 10)
	if got, want := pathStrings(paths), []string{"root@1.0 v@1.9 t@1.0", "root@1.0 v@1.10 t@1.0"}; !reflect.DeepEqual(got, want) || !complete {
		t.Errorf("AllPathsLimit = %q, %v; want %q, true", got, complete, want)
	}
	paths, complete = g.AllPathsLimit(root, tgt, 1)
	if got, want := pathStrings(paths), []string{"root@1.0 v@1.9 t@1.0"}; !reflect.DeepEqual(got, want) || complete {
		t.Errorf("AllPathsLimit limit 1 = %q, %v; want %q, false", got, complete, want)
	}
}
