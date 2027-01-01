package graph

import (
	"fmt"
	"strings"
	"testing"
)

// ladder returns a graph of stacked diamonds: the root depends on both modules
// of the first layer, each module of a layer on both of the next, and the last
// layer on "leaf". It has 2*layers+2 modules, 4*layers edges and 2^layers
// paths from the root to the leaf.
func ladder(layers int) (*Graph, int) {
	key := func(layer, side int) ModuleKey {
		return ModuleKey{Name: fmt.Sprintf("m%02d_%d", layer, side), Version: "1.0"}
	}
	root := ModuleKey{Name: "root", Version: "1.0"}
	leaf := ModuleKey{Name: "leaf", Version: "1.0"}
	modules := []SimpleModule{
		{Name: root.Name, Version: root.Version, Dependencies: []ModuleKey{key(0, 0), key(0, 1)}},
		{Name: leaf.Name, Version: leaf.Version},
	}
	edges := 2
	for layer := range layers {
		deps := []ModuleKey{leaf}
		if layer+1 < layers {
			deps = []ModuleKey{key(layer+1, 0), key(layer+1, 1)}
		}
		for side := range 2 {
			k := key(layer, side)
			modules = append(modules, SimpleModule{Name: k.Name, Version: k.Version, Dependencies: deps})
			edges += len(deps)
		}
	}
	return Build(root, modules), edges
}

func TestToTextWritesEachEdgeOnce(t *testing.T) {
	g, edges := ladder(16)
	text := g.ToText()
	tree := text[strings.Index(text, "root@1.0\n├"):]
	// The root's line, then one line for every edge.
	if got := strings.Count(tree, "\n"); got != edges+1 {
		t.Errorf("tree has %d lines, want %d", got, edges+1)
	}
	if !strings.Contains(tree, "m01_0@1.0 (*)\n") {
		t.Error("a repeated module is not marked (*)")
	}
	// A module without dependencies has nothing left out.
	if strings.Contains(tree, "leaf@1.0 (*)") {
		t.Error("leaf is marked (*)")
	}
}

func TestToTextMarksCycles(t *testing.T) {
	root := ModuleKey{Name: "root", Version: "1.0"}
	a := ModuleKey{Name: "a", Version: "1.0"}
	g := Build(root, []SimpleModule{
		{Name: "root", Version: "1.0", Dependencies: []ModuleKey{a}},
		{Name: "a", Version: "1.0", Dependencies: []ModuleKey{root}},
	})
	if text := g.ToText(); !strings.Contains(text, "└── root@1.0 (circular)\n") {
		t.Errorf("cycle not marked:\n%s", text)
	}
}

func TestExplanationsAreBounded(t *testing.T) {
	g, _ := ladder(16) // 65,536 paths to the leaf

	explanation, err := g.Explain("leaf")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(explanation.DependencyChains); got != maxDependencyChains {
		t.Errorf("Explain returned %d chains, want %d", got, maxDependencyChains)
	}
	if !explanation.MoreChains {
		t.Error("MoreChains = false, want true")
	}

	chains, err := g.WhyIncluded("leaf")
	if err != nil {
		t.Fatal(err)
	}
	if len(chains) != maxDependencyChains {
		t.Errorf("WhyIncluded returned %d chains, want %d", len(chains), maxDependencyChains)
	}

	text, err := g.ToExplainText("leaf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "More paths exist") {
		t.Error("ToExplainText does not say that paths were left out")
	}
}

func TestExplanationWithFewPathsIsComplete(t *testing.T) {
	g, _ := ladder(2)
	explanation, err := g.Explain("leaf")
	if err != nil {
		t.Fatal(err)
	}
	if len(explanation.DependencyChains) != 4 || explanation.MoreChains {
		t.Errorf("chains = %d, MoreChains = %v, want 4, false",
			len(explanation.DependencyChains), explanation.MoreChains)
	}
}
