package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const separatorWidth = 60 // Width of separator lines in text output

// BazelModGraph represents Bazel's mod graph JSON output structure.
// This matches the output of `bazel mod graph --output=json`.
type BazelModGraph struct {
	Key                  string            `json:"key"`
	Name                 string            `json:"name,omitempty"`
	Version              string            `json:"version,omitempty"`
	Dependencies         []BazelDependency `json:"dependencies,omitempty"`
	IndirectDependencies []BazelDependency `json:"indirectDependencies,omitempty"`
	Cycles               []BazelDependency `json:"cycles,omitempty"`
	Root                 bool              `json:"root,omitempty"`
}

// BazelDependency represents a dependency in Bazel's module graph.
type BazelDependency struct {
	Key                  string            `json:"key"`
	Dependencies         []BazelDependency `json:"dependencies,omitempty"`
	IndirectDependencies []BazelDependency `json:"indirectDependencies,omitempty"`
	Cycles               []BazelDependency `json:"cycles,omitempty"`
	Unexpanded           bool              `json:"unexpanded,omitempty"`
}

// ToJSON outputs the graph in Bazel-compatible mod graph JSON format.
func (g *Graph) ToJSON() ([]byte, error) {
	bazelGraph := g.toBazelFormat()
	return json.MarshalIndent(bazelGraph, "", "  ")
}

// toBazelFormat converts the graph to Bazel's JSON format.
func (g *Graph) toBazelFormat() *BazelModGraph {
	rootNode := g.Modules[g.Root]
	if rootNode == nil {
		return &BazelModGraph{}
	}

	visited := map[ModuleKey]bool{g.Root: true}
	onPath := map[ModuleKey]bool{g.Root: true}
	deps, cycles := g.buildBazelDeps(rootNode, visited, onPath)
	return &BazelModGraph{
		Key:          g.Root.String(),
		Name:         g.Root.Name,
		Version:      g.Root.Version,
		Root:         true,
		Dependencies: deps,
		Cycles:       cycles,
	}
}

// buildBazelDeps recursively builds Bazel-format dependencies. Edges closing
// a cycle belong to the parent's cycles list; other outgoing edges of cycle
// participants still need to be expanded.
func (g *Graph) buildBazelDeps(node *Node, visited, onPath map[ModuleKey]bool) (deps, cycles []BazelDependency) {
	if node == nil {
		return nil, nil
	}
	for _, depKey := range node.Dependencies {
		bazelDep := BazelDependency{Key: depKey.String()}
		if onPath[depKey] {
			bazelDep.Unexpanded = true
			cycles = append(cycles, bazelDep)
			continue
		}
		if visited[depKey] {
			bazelDep.Unexpanded = true
		} else {
			visited[depKey] = true
			onPath[depKey] = true
			bazelDep.Dependencies, bazelDep.Cycles = g.buildBazelDeps(g.Modules[depKey], visited, onPath)
			delete(onPath, depKey)
		}
		deps = append(deps, bazelDep)
	}
	return deps, cycles
}

// ToDOT outputs the graph in Graphviz DOT format.
func (g *Graph) ToDOT() string {
	var buf bytes.Buffer

	buf.WriteString("digraph dependencies {\n")
	buf.WriteString("  rankdir=LR;\n")
	buf.WriteString("  node [shape=box];\n\n")

	keys := make([]ModuleKey, 0, len(g.Modules))
	for key := range g.Modules {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, compareKeys)

	// Add nodes (using explicit quotes for DOT format compatibility)
	for _, key := range keys {
		node := g.Modules[key]
		label := key.Name + "\n" + key.Version
		attrs := fmt.Sprintf("label=%q", label)
		if node.IsRoot {
			attrs += ", style=bold"
		}
		if node.DevDependency {
			attrs += ", style=dashed"
		}
		fmt.Fprintf(&buf, "  %q [%s];\n", key.String(), attrs)
	}

	buf.WriteString("\n")

	// Add edges
	for _, key := range keys {
		for _, dep := range g.Modules[key].Dependencies {
			fmt.Fprintf(&buf, "  %q -> %q;\n", key.String(), dep.String())
		}
	}

	buf.WriteString("}\n")
	return buf.String()
}

// ToText outputs a human-readable text representation of the graph.
func (g *Graph) ToText() string {
	var buf bytes.Buffer

	fmt.Fprintf(&buf, "Dependency Graph (root: %s)\n", g.Root.String())
	buf.WriteString(strings.Repeat("=", separatorWidth) + "\n\n")

	// Get stats
	stats := g.Stats()
	fmt.Fprintf(&buf, "Total modules: %d\n", stats.TotalModules)
	fmt.Fprintf(&buf, "Direct dependencies: %d\n", stats.DirectDependencies)
	fmt.Fprintf(&buf, "Transitive dependencies: %d\n", stats.TransitiveDependencies)
	fmt.Fprintf(&buf, "Max depth: %d\n", stats.MaxDepth)
	if stats.DevDependencies > 0 {
		fmt.Fprintf(&buf, "Dev dependencies: %d\n", stats.DevDependencies)
	}
	buf.WriteString("\n")

	// Print tree from root
	buf.WriteString("Dependency Tree:\n")
	g.printTree(&buf, g.Root, "", true, true, make(map[ModuleKey]bool), make(map[ModuleKey]bool))

	return buf.String()
}

// printTree writes key and the tree below it. A module's dependencies are
// written the first time it appears; later places are marked "(*)", so the
// output stays in proportion to the graph, not to the number of paths in it.
// onPath holds the modules above key, and expanded those already written out.
func (g *Graph) printTree(buf *bytes.Buffer, key ModuleKey, prefix string, isLast, isRoot bool, onPath, expanded map[ModuleKey]bool) {
	// Print current node
	connector := "├── "
	if isLast {
		connector = "└── "
	}
	if isRoot {
		buf.WriteString(key.String())
	} else {
		buf.WriteString(prefix + connector + key.String())
	}

	node := g.Modules[key]
	if node != nil && node.DevDependency {
		buf.WriteString(" (dev)")
	}

	switch {
	case onPath[key]:
		buf.WriteString(" (circular)\n")
		return
	case expanded[key] && node != nil && len(node.Dependencies) > 0:
		buf.WriteString(" (*)\n")
		return
	}
	buf.WriteString("\n")

	if node == nil {
		return
	}
	expanded[key] = true
	onPath[key] = true
	defer delete(onPath, key)

	// Print children
	for i, dep := range node.Dependencies {
		isLastChild := i == len(node.Dependencies)-1
		childPrefix := prefix
		if !isRoot {
			if isLast {
				childPrefix += "    "
			} else {
				childPrefix += "│   "
			}
		}
		g.printTree(buf, dep, childPrefix, isLastChild, false, onPath, expanded)
	}
}

// ToExplainText outputs a human-readable explanation for a specific module.
func (g *Graph) ToExplainText(moduleName string) (string, error) {
	explanation, err := g.Explain(moduleName)
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer

	fmt.Fprintf(&buf, "Explanation for: %s\n", explanation.Module.String())
	buf.WriteString(strings.Repeat("=", separatorWidth) + "\n\n")

	// Version selection info
	if explanation.Selection != nil {
		buf.WriteString("Version Selection:\n")
		fmt.Fprintf(&buf, "  Selected version: %s\n", explanation.Selection.SelectedVersion)
		fmt.Fprintf(&buf, "  Strategy: %s\n", explanation.Selection.Strategy)
		fmt.Fprintf(&buf, "  Deciding factor: %s\n", explanation.Selection.DecidingFactor)

		if len(explanation.Selection.Candidates) > 0 {
			buf.WriteString("\n  Candidates considered:\n")
			for _, c := range explanation.Selection.Candidates {
				status := "  "
				if c.Selected {
					status = "✓ "
				}
				requesters := make([]string, len(c.RequestedBy))
				for i, r := range c.RequestedBy {
					requesters[i] = r.String()
				}
				fmt.Fprintf(&buf, "    %s%s - requested by: %s\n",
					status, c.Version, strings.Join(requesters, ", "))
				if !c.Selected && c.RejectionReason != "" {
					fmt.Fprintf(&buf, "      Reason not selected: %s\n", c.RejectionReason)
				}
			}
		}
	}

	// Dependency chains
	if len(explanation.DependencyChains) > 0 {
		buf.WriteString("\nDependency Chains (paths from root):\n")
		for i, chain := range explanation.DependencyChains {
			fmt.Fprintf(&buf, "  %d. %s\n", i+1, chain.String())
		}
		if explanation.MoreChains {
			fmt.Fprintf(&buf, "  More paths exist; these are the %d shortest.\n", len(explanation.DependencyChains))
		}
	}

	return buf.String(), nil
}

// ToModuleList outputs a flat list of modules, similar to ResolutionList.
func (g *Graph) ToModuleList() []ModuleInfo {
	modules := make([]ModuleInfo, 0, len(g.Modules))

	for key, node := range g.Modules {
		if key == g.Root {
			continue // Skip root module
		}

		requiredBy := make([]string, len(node.Dependents))
		for i, dep := range node.Dependents {
			requiredBy[i] = dep.String()
		}

		modules = append(modules, ModuleInfo{
			Name:          key.Name,
			Version:       key.Version,
			DevDependency: node.DevDependency,
			RequiredBy:    requiredBy,
		})
	}

	// Sort by key for deterministic output, including multiple versions.
	slices.SortFunc(modules, func(a, b ModuleInfo) int {
		return compareKeys(ModuleKey{Name: a.Name, Version: a.Version}, ModuleKey{Name: b.Name, Version: b.Version})
	})

	return modules
}

// ModuleInfo represents a module in the flat list output.
type ModuleInfo struct {
	Name          string   `json:"name"`
	Version       string   `json:"version"`
	DevDependency bool     `json:"dev_dependency,omitempty"`
	RequiredBy    []string `json:"required_by,omitempty"`
}
