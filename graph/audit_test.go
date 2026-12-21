package graph

import (
	"slices"
	"strings"
	"testing"

	"github.com/albertocavalcante/go-bzlmod/selection"
)

func TestBuildFromSelectionUsesExactResolvedKeys(t *testing.T) {
	root := key("root")
	old := ModuleKey{Name: "module", Version: "1.0"}
	newer := ModuleKey{Name: "module", Version: "2.0"}
	// Refer to both versions of module (as allowed by multiple_version_override).
	result := &selection.Result{ResolvedGraph: map[ModuleKey]*selection.Module{
		root:  {Key: root, Deps: []selection.DepSpec{{Name: old.Name, Version: old.Version}, {Name: newer.Name, Version: newer.Version}}},
		old:   {Key: old},
		newer: {Key: newer},
	}}
	g := NewBuilder().BuildFromSelection(result, root)
	if got := g.DirectDeps(root); !slices.Equal(got, []ModuleKey{old, newer}) {
		t.Errorf("root dependencies = %v, want both selected versions", got)
	}
	for _, dep := range []ModuleKey{old, newer} {
		if got := g.DirectDependents(dep); !slices.Equal(got, []ModuleKey{root}) {
			t.Errorf("%s dependents = %v, want root", dep, got)
		}
	}
}

func TestGraphJSONIncludesDependenciesOfCycleParticipants(t *testing.T) {
	root, a, b, leaf := key("root"), key("a"), key("b"), key("leaf")
	g := Build(root, []SimpleModule{
		{Name: root.Name, Version: root.Version, Dependencies: []ModuleKey{a}},
		{Name: a.Name, Version: a.Version, Dependencies: []ModuleKey{b}},
		{Name: b.Name, Version: b.Version, Dependencies: []ModuleKey{a, leaf}},
		{Name: leaf.Name, Version: leaf.Version},
	})
	output := g.toBazelFormat()
	if len(output.Dependencies) != 1 || len(output.Dependencies[0].Dependencies) != 1 {
		t.Fatalf("cycle participant's dependencies were lost: %+v", output)
	}
	dep := output.Dependencies[0].Dependencies[0]
	if dep.Key != b.String() || len(dep.Cycles) != 1 || dep.Cycles[0].Key != a.String() || !dep.Cycles[0].Unexpanded {
		t.Errorf("cycle back edge should be recorded under %s: %+v", b, dep)
	}
	if len(dep.Dependencies) != 1 || dep.Dependencies[0].Key != leaf.String() {
		t.Errorf("ordinary dependency of cycle participant should remain: %+v", dep.Dependencies)
	}
}

func TestGraphTextShowsDependencyTreeHierarchy(t *testing.T) {
	g := createTestGraph()
	want := "root@1.0.0\n├── a@1.0.0\n│   └── c@2.0.0\n└── b@1.0.0\n    └── c@2.0.0\n"
	if got := g.ToText(); !strings.Contains(got, want) {
		t.Errorf("expected tree hierarchy:\n%s\ngot:\n%s", want, got)
	}
}

func TestGraphDeterministicExportsWithMultipleVersions(t *testing.T) {
	root := key("root")
	v9, v10 := ModuleKey{Name: "dep", Version: "1.9"}, ModuleKey{Name: "dep", Version: "1.10"}
	g := Build(root, []SimpleModule{
		{Name: root.Name, Version: root.Version, Dependencies: []ModuleKey{v10, v9}},
		{Name: v10.Name, Version: v10.Version},
		{Name: v9.Name, Version: v9.Version},
	})
	wantDOT := g.ToDOT()
	for range 20 {
		if got := g.ToDOT(); got != wantDOT {
			t.Fatalf("DOT export differed\n%s\n%s", wantDOT, got)
		}
		list := g.ToModuleList()
		if len(list) != 2 || list[0].Version != v9.Version || list[1].Version != v10.Version {
			t.Fatalf("unordered module versions: %+v", list)
		}
	}
}

func TestGraphAllPathsLimitDistinguishesAmbiguousDisplayKeys(t *testing.T) {
	root, target := key("root"), key("target")
	empty := ModuleKey{Name: "dep"}
	underscore := ModuleKey{Name: "dep", Version: "_"}
	g := Build(root, []SimpleModule{
		{Name: root.Name, Version: root.Version, Dependencies: []ModuleKey{empty, underscore}},
		{Name: empty.Name, Version: empty.Version, Dependencies: []ModuleKey{target}},
		{Name: underscore.Name, Version: underscore.Version, Dependencies: []ModuleKey{target}},
		{Name: target.Name, Version: target.Version},
	})
	paths, complete := g.AllPathsLimit(root, target, 2)
	if !complete || len(paths) != 2 || paths[0][1] != empty || paths[1][1] != underscore {
		t.Fatalf("distinct paths with identical display keys were collapsed: %v, complete=%v", paths, complete)
	}
}
