package graph

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/albertocavalcante/go-bzlmod/selection/version"
)

// Get returns the node for a module key, or nil if not found.
func (g *Graph) Get(key ModuleKey) *Node {
	return g.Modules[key]
}

// GetByName returns the node for a module by name (any version).
// Returns nil if not found.
func (g *Graph) GetByName(name string) *Node {
	for key, node := range g.Modules {
		if key.Name == name {
			return node
		}
	}
	return nil
}

// Contains returns true if the graph contains the given module.
func (g *Graph) Contains(key ModuleKey) bool {
	_, ok := g.Modules[key]
	return ok
}

// ContainsName returns true if the graph contains a module with the given name.
func (g *Graph) ContainsName(name string) bool {
	return g.GetByName(name) != nil
}

// DirectDeps returns the direct dependencies of a module.
func (g *Graph) DirectDeps(key ModuleKey) []ModuleKey {
	if node := g.Modules[key]; node != nil {
		return node.Dependencies
	}
	return nil
}

// DirectDependents returns modules that directly depend on the given module.
func (g *Graph) DirectDependents(key ModuleKey) []ModuleKey {
	if node := g.Modules[key]; node != nil {
		return node.Dependents
	}
	return nil
}

// TransitiveDeps returns all transitive dependencies of a module.
// The result is in breadth-first order.
func (g *Graph) TransitiveDeps(key ModuleKey) []ModuleKey {
	result := make([]ModuleKey, 0)
	visited := make(map[ModuleKey]bool)

	queue := []ModuleKey{key}
	visited[key] = true

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		node := g.Modules[current]
		if node == nil {
			continue
		}

		for _, dep := range node.Dependencies {
			if !visited[dep] {
				visited[dep] = true
				result = append(result, dep)
				queue = append(queue, dep)
			}
		}
	}

	return result
}

// TransitiveDependents returns all modules that transitively depend on the given module.
// The result is in breadth-first order (closest dependents first).
func (g *Graph) TransitiveDependents(key ModuleKey) []ModuleKey {
	result := make([]ModuleKey, 0)
	visited := make(map[ModuleKey]bool)

	queue := []ModuleKey{key}
	visited[key] = true

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		node := g.Modules[current]
		if node == nil {
			continue
		}

		for _, dep := range node.Dependents {
			if !visited[dep] {
				visited[dep] = true
				result = append(result, dep)
				queue = append(queue, dep)
			}
		}
	}

	return result
}

// Path finds the shortest dependency path from one module to another.
// Returns nil if no path exists.
func (g *Graph) Path(from, to ModuleKey) []ModuleKey {
	if from == to {
		return []ModuleKey{from}
	}

	// A predecessor per visited node keeps the search linear in graph size.
	// Copying entire paths at each step can consume quadratic memory for a
	// long chain of dependencies.
	parents := map[ModuleKey]ModuleKey{from: from}
	queue := []ModuleKey{from}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		node := g.Modules[current]
		if node == nil {
			continue
		}
		for _, dep := range node.Dependencies {
			if _, visited := parents[dep]; visited {
				continue
			}
			parents[dep] = current
			if dep == to {
				path := []ModuleKey{to}
				for path[len(path)-1] != from {
					path = append(path, parents[path[len(path)-1]])
				}
				slices.Reverse(path)
				return path
			}
			queue = append(queue, dep)
		}
	}

	return nil
}

// AllPaths finds all dependency paths from one module to another.
// This can be expensive for large graphs with many paths.
func (g *Graph) AllPaths(from, to ModuleKey) [][]ModuleKey {
	var result [][]ModuleKey
	g.findAllPaths(from, to, []ModuleKey{from}, make(map[ModuleKey]bool), &result)
	return result
}

func (g *Graph) findAllPaths(current, target ModuleKey, path []ModuleKey, visited map[ModuleKey]bool, result *[][]ModuleKey) {
	if current == target {
		pathCopy := make([]ModuleKey, len(path))
		copy(pathCopy, path)
		*result = append(*result, pathCopy)
		return
	}

	visited[current] = true
	defer func() { visited[current] = false }()

	node := g.Modules[current]
	if node == nil {
		return
	}

	for _, dep := range node.Dependencies {
		if !visited[dep] {
			g.findAllPaths(dep, target, append(path, dep), visited, result)
		}
	}
}

// AllPathsLimit returns at most limit simple dependency paths from one module
// to another, shortest first and, among paths of one length, in lexical
// order of their modules (see compareKeys). complete reports whether every path was
// returned. Unlike AllPaths, it finds each path with a bounded number of
// breadth-first searches (Yen's k-shortest-paths algorithm), so a graph with
// exponentially many paths, cyclic or not, cannot make it run unbounded. A
// limit below 1 counts as 1. Duplicate edges count once.
func (g *Graph) AllPathsLimit(from, to ModuleKey, limit int) (paths [][]ModuleKey, complete bool) {
	limit = max(limit, 1)
	if from == to {
		return [][]ModuleKey{{from}}, true
	}
	search := g.newPathSearch()
	first := search.firstPath(from, to, nil, nil)
	if first == nil {
		return nil, true
	}
	paths = [][]ModuleKey{first}
	var candidates [][]ModuleKey
	seen := map[string]bool{pathKey(first): true}
	for len(paths) <= limit {
		last := paths[len(paths)-1]
		// Every path not found yet leaves some found path's prefix at a
		// spur node: search from each spur node of the last path, banning
		// the prefix's nodes and the edges found paths take from it.
		for i := range len(last) - 1 {
			// The path already used the sole outgoing edge, leaving no spur.
			if len(search.deps[last[i]]) <= 1 {
				continue
			}
			prefix := last[:i+1]
			bannedEdges := map[ModuleKey]bool{}
			for _, p := range paths {
				if len(p) > i+1 && slices.Equal(p[:i+1], prefix) {
					bannedEdges[p[i+1]] = true
				}
			}
			if len(bannedEdges) == len(search.deps[last[i]]) {
				continue
			}
			bannedNodes := make(map[ModuleKey]bool, i)
			for _, k := range prefix[:i] {
				bannedNodes[k] = true
			}
			spur := search.firstPath(last[i], to, bannedNodes, bannedEdges)
			if spur == nil {
				continue
			}
			candidate := append(slices.Clone(prefix[:i]), spur...)
			if key := pathKey(candidate); !seen[key] {
				seen[key] = true
				candidates = append(candidates, candidate)
			}
		}
		if len(candidates) == 0 {
			return paths, true
		}
		bestIndex := 0
		for i := 1; i < len(candidates); i++ {
			if comparePaths(candidates[i], candidates[bestIndex]) < 0 {
				bestIndex = i
			}
		}
		paths = append(paths, candidates[bestIndex])
		candidates = slices.Delete(candidates, bestIndex, bestIndex+1)
	}
	return paths[:limit], false
}

// ShortestPaths returns the dependency paths of minimal length from one module
// to another, at most limit of them, in lexical order of their modules (see
// compareKeys). A limit below 1 returns every shortest path, which can be
// exponentially many.
// complete reports whether every shortest path was returned. Duplicate edges
// count once, and a shortest path never repeats a module.
func (g *Graph) ShortestPaths(from, to ModuleKey, limit int) (paths [][]ModuleKey, complete bool) {
	if g.Modules[from] == nil || g.Modules[to] == nil {
		return nil, true
	}
	// Distances to "to", so the walk below takes only edges on a shortest
	// path.
	reverse := make(map[ModuleKey][]ModuleKey)
	for key, node := range g.Modules {
		for _, dep := range node.Dependencies {
			reverse[dep] = append(reverse[dep], key)
		}
	}
	dist := map[ModuleKey]int{to: 0}
	for queue := []ModuleKey{to}; len(queue) > 0; queue = queue[1:] {
		for _, prev := range reverse[queue[0]] {
			if _, ok := dist[prev]; !ok {
				dist[prev] = dist[queue[0]] + 1
				queue = append(queue, prev)
			}
		}
	}
	if _, ok := dist[from]; !ok {
		return nil, true
	}
	// A depth-first walk over children in key order lists the paths in
	// lexical order; it stops at the first path past the limit.
	var walk func(path []ModuleKey) bool
	walk = func(path []ModuleKey) bool {
		cur := path[len(path)-1]
		if cur == to {
			if limit > 0 && len(paths) == limit {
				return false
			}
			paths = append(paths, slices.Clone(path))
			return true
		}
		for _, next := range g.sortedDependencies(cur) {
			if d, ok := dist[next]; ok && d == dist[cur]-1 && !walk(append(path, next)) {
				return false
			}
		}
		return true
	}
	complete = walk([]ModuleKey{from})
	return paths, complete
}

// compareKeys is the order of modules within paths: by name, then by Bazel's
// version order, so x@1.9 comes before x@1.10, then by the literal version
// for versions Bazel compares equal. A version Bazel cannot parse comes after
// every one it can, and such versions compare as strings, so the order stays
// total; version.Compare alone would mix the two orders.
func compareKeys(a, b ModuleKey) int {
	if a == b {
		return 0
	}
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}
	return cmp.Or(version.CompareForSort(a.Version, b.Version), strings.Compare(a.Version, b.Version))
}

// pathSearch caches adjacency for one AllPathsLimit query. A spur search
// changes only the edges and nodes it excludes, so rebuilding the reverse
// graph or re-sorting dependencies for each spur is unnecessary.
type pathSearch struct {
	deps    map[ModuleKey][]ModuleKey
	reverse map[ModuleKey][]ModuleKey
}

func (g *Graph) newPathSearch() pathSearch {
	search := pathSearch{
		deps:    make(map[ModuleKey][]ModuleKey, len(g.Modules)),
		reverse: make(map[ModuleKey][]ModuleKey, len(g.Modules)),
	}
	for key, node := range g.Modules {
		if node == nil {
			continue
		}
		search.deps[key] = g.sortedDependencies(key)
		for _, dep := range search.deps[key] {
			search.reverse[dep] = append(search.reverse[dep], key)
		}
	}
	return search
}

// firstPath returns the shortest path from from to to, lexically smallest
// among equals, that avoids bannedNodes and leaves from by no edge into
// bannedFirst; nil if there is none.
func (s pathSearch) firstPath(from, to ModuleKey, bannedNodes, bannedFirst map[ModuleKey]bool) []ModuleKey {
	_, fromExists := s.deps[from]
	_, toExists := s.deps[to]
	if !fromExists || !toExists || bannedNodes[to] {
		return nil
	}
	dist := map[ModuleKey]int{to: 0}
	for queue := []ModuleKey{to}; len(queue) > 0; queue = queue[1:] {
		cur := queue[0]
		for _, prev := range s.reverse[cur] {
			if _, ok := dist[prev]; ok || bannedNodes[prev] || (prev == from && bannedFirst[cur]) {
				continue
			}
			dist[prev] = dist[cur] + 1
			queue = append(queue, prev)
		}
	}
	distance, ok := dist[from]
	if !ok {
		return nil
	}
	path := make([]ModuleKey, 1, distance+1)
	path[0] = from
	for cur := from; cur != to; {
		for _, next := range s.deps[cur] {
			if d, ok := dist[next]; ok && d == dist[cur]-1 && (cur != from || !bannedFirst[next]) {
				cur = next
				break
			}
		}
		path = append(path, cur)
	}
	return path
}

// comparePaths orders paths by length, then lexically by compareKeys.
func comparePaths(a, b []ModuleKey) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), slices.CompareFunc(a, b, compareKeys))
}

func pathKey(p []ModuleKey) string {
	// Quoted components make the identity unambiguous even for a graph
	// constructed with keys containing separators or invalid Bazel versions.
	const estimatedKeyBytes = 24
	key := make([]byte, 0, len(p)*estimatedKeyBytes)
	for _, k := range p {
		key = strconv.AppendQuote(key, k.Name)
		key = strconv.AppendQuote(key, k.Version)
	}
	return string(key)
}

// sortedDependencies returns key's dependencies in compareKeys order, each
// once.
func (g *Graph) sortedDependencies(key ModuleKey) []ModuleKey {
	node := g.Modules[key]
	if node == nil {
		return nil
	}
	deps := slices.Clone(node.Dependencies)
	slices.SortFunc(deps, compareKeys)
	return slices.Compact(deps)
}

// maxDependencyChains is the most chains Explain and WhyIncluded return. The
// number of paths to a module grows exponentially with shared dependencies.
const maxDependencyChains = 100

// Explain returns a detailed explanation of why a module is at its current
// version. DependencyChains holds at most 100 paths, the shortest first, and
// MoreChains reports that others were left out.
func (g *Graph) Explain(moduleName string) (*Explanation, error) {
	node := g.GetByName(moduleName)
	if node == nil {
		return nil, fmt.Errorf("module %q not found in graph", moduleName)
	}

	explanation := &Explanation{
		Module:    node.Key,
		Selection: node.Selection,
	}

	// Find the paths from root to this module
	paths, complete := g.AllPathsLimit(g.Root, node.Key, maxDependencyChains)
	explanation.MoreChains = !complete
	for _, path := range paths {
		chain := DependencyChain{
			Path: path,
		}
		// Get the requested version from the immediate parent
		// Path must have at least 2 nodes to have a parent
		if len(path) >= 2 {
			parent := path[len(path)-2]
			if requestedVersion, ok := node.RequestedVersions[parent]; ok {
				chain.RequestedVersion = requestedVersion
			}
		}
		explanation.DependencyChains = append(explanation.DependencyChains, chain)
	}

	// Build request summary
	explanation.RequestSummary = g.buildRequestSummary(node)

	return explanation, nil
}

func (g *Graph) buildRequestSummary(node *Node) string {
	if node.Selection == nil || len(node.Selection.Candidates) == 0 {
		return fmt.Sprintf("%s is at version %s", node.Key.Name, node.Key.Version)
	}

	var parts []string
	for _, candidate := range node.Selection.Candidates {
		requesters := make([]string, len(candidate.RequestedBy))
		for i, r := range candidate.RequestedBy {
			requesters[i] = r.String()
		}
		part := fmt.Sprintf("  %s requested by: %s", candidate.Version, strings.Join(requesters, ", "))
		if candidate.Selected {
			part += " [SELECTED]"
		}
		parts = append(parts, part)
	}

	return fmt.Sprintf("%s version selection:\n%s\nStrategy: %s (%s)",
		node.Key.Name,
		strings.Join(parts, "\n"),
		node.Selection.Strategy,
		node.Selection.DecidingFactor,
	)
}

// WhyIncluded returns the dependency chains that cause a module to be
// included: at most 100, the shortest first. AllPathsLimit reports whether
// there are more.
func (g *Graph) WhyIncluded(moduleName string) ([]DependencyChain, error) {
	node := g.GetByName(moduleName)
	if node == nil {
		return nil, fmt.Errorf("module %q not found in graph", moduleName)
	}

	paths, _ := g.AllPathsLimit(g.Root, node.Key, maxDependencyChains)
	chains := make([]DependencyChain, len(paths))
	for i, path := range paths {
		chains[i] = DependencyChain{Path: path}
	}

	return chains, nil
}

// Stats returns statistics about the graph.
func (g *Graph) Stats() GraphStats {
	stats := GraphStats{
		TotalModules: len(g.Modules),
	}

	// Count direct dependencies of root
	if root := g.Modules[g.Root]; root != nil {
		stats.DirectDependencies = len(root.Dependencies)
	}

	// Count transitive (all minus root and direct)
	stats.TransitiveDependencies = stats.TotalModules - stats.DirectDependencies - 1
	if stats.TransitiveDependencies < 0 {
		stats.TransitiveDependencies = 0
	}

	// Count dev dependencies
	for _, node := range g.Modules {
		if node.DevDependency {
			stats.DevDependencies++
		}
	}

	// Calculate max depth
	stats.MaxDepth = g.calculateMaxDepth()

	return stats
}

func (g *Graph) calculateMaxDepth() int {
	depths := make(map[ModuleKey]int)
	onPath := make(map[ModuleKey]bool)
	var maxDepth int

	var dfs func(key ModuleKey, depth int)
	dfs = func(key ModuleKey, depth int) {
		// Follow Bazel's cycle-safe traversal pattern (ModExecutor.notCycle):
		// if a node is already on the current DFS path, this edge is a cycle back-edge.
		if onPath[key] {
			return
		}
		if existingDepth, ok := depths[key]; ok && existingDepth >= depth {
			return
		}

		onPath[key] = true
		defer delete(onPath, key)

		depths[key] = depth
		if depth > maxDepth {
			maxDepth = depth
		}

		node := g.Modules[key]
		if node == nil {
			return
		}
		for _, dep := range node.Dependencies {
			dfs(dep, depth+1)
		}
	}

	dfs(g.Root, 0)
	return maxDepth
}

// Roots returns all root nodes (nodes with no dependents).
// In a typical dependency graph, there should be exactly one root.
func (g *Graph) Roots() []ModuleKey {
	var roots []ModuleKey
	for key, node := range g.Modules {
		if len(node.Dependents) == 0 {
			roots = append(roots, key)
		}
	}
	return roots
}

// Leaves returns all leaf nodes (nodes with no dependencies).
func (g *Graph) Leaves() []ModuleKey {
	var leaves []ModuleKey
	for key, node := range g.Modules {
		if len(node.Dependencies) == 0 {
			leaves = append(leaves, key)
		}
	}
	return leaves
}

// HasCycles returns true if the graph contains cycles.
func (g *Graph) HasCycles() bool {
	visited := make(map[ModuleKey]bool)
	recStack := make(map[ModuleKey]bool)

	var hasCycle func(key ModuleKey) bool
	hasCycle = func(key ModuleKey) bool {
		visited[key] = true
		recStack[key] = true

		node := g.Modules[key]
		if node != nil {
			for _, dep := range node.Dependencies {
				if !visited[dep] {
					if hasCycle(dep) {
						return true
					}
				} else if recStack[dep] {
					return true
				}
			}
		}

		recStack[key] = false
		return false
	}

	for key := range g.Modules {
		if !visited[key] {
			if hasCycle(key) {
				return true
			}
		}
	}

	return false
}

// FindCycles returns a cycle for each back edge discovered in a depth-first
// traversal. It detects cyclic regions without enumerating every simple cycle.
func (g *Graph) FindCycles() [][]ModuleKey {
	var cycles [][]ModuleKey
	visited := make(map[ModuleKey]bool)
	recStack := make(map[ModuleKey]bool)
	path := make([]ModuleKey, 0)

	var findCycles func(key ModuleKey)
	findCycles = func(key ModuleKey) {
		visited[key] = true
		recStack[key] = true
		path = append(path, key)

		node := g.Modules[key]
		if node != nil {
			for _, dep := range node.Dependencies {
				if !visited[dep] {
					findCycles(dep)
				} else if recStack[dep] {
					// Found a cycle, extract it
					cycleStart := -1
					for i, k := range path {
						if k == dep {
							cycleStart = i
							break
						}
					}
					if cycleStart >= 0 {
						cycle := make([]ModuleKey, len(path)-cycleStart)
						copy(cycle, path[cycleStart:])
						cycles = append(cycles, cycle)
					}
				}
			}
		}

		path = path[:len(path)-1]
		recStack[key] = false
	}

	for key := range g.Modules {
		if !visited[key] {
			findCycles(key)
		}
	}

	return cycles
}
