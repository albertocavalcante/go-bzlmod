package selection

import (
	"fmt"
	"testing"
)

// A layered graph with two candidate versions of each module and two edges to
// the next layer. Every root-to-leaf route encounters shared dependencies, and
// different parents request different versions within the same compatibility
// group. The fixture has width*depth*2 candidates plus the root and two direct dependents.
func benchmarkLayeredSelection(width, depth int) *DepGraph {
	root := ModuleKey{Name: "root", Version: "1.0"}
	g := &DepGraph{RootKey: root, Modules: map[ModuleKey]*Module{root: {Key: root}}}
	name := func(layer, i int) string { return fmt.Sprintf("dep_%02d_%03d", layer, i) }
	dep := func(layer, i int, version string) DepSpec {
		return DepSpec{Name: name(layer, i), Version: version, MaxCompatibilityLevel: -1}
	}
	for _, version := range []string{"1.0", "2.0"} {
		key := ModuleKey{Name: "request_" + version[:1], Version: "1.0"}
		g.Modules[root].Deps = append(g.Modules[root].Deps, DepSpec{Name: key.Name, Version: key.Version, MaxCompatibilityLevel: -1})
		module := &Module{Key: key, Deps: make([]DepSpec, 0, width)}
		for i := range width {
			module.Deps = append(module.Deps, dep(0, i, version))
		}
		g.Modules[key] = module
	}
	for layer := range depth {
		for i := range width {
			for _, version := range []string{"1.0", "2.0"} {
				key := ModuleKey{Name: name(layer, i), Version: version}
				module := &Module{Key: key}
				if layer+1 < depth {
					module.Deps = []DepSpec{
						dep(layer+1, i, "1.0"),
						dep(layer+1, (i+1)%width, "2.0"),
					}
				}
				g.Modules[key] = module
			}
		}
	}
	return g
}

func BenchmarkSelectionLayered(b *testing.B) {
	for _, size := range []struct{ width, depth int }{{8, 4}, {16, 8}, {32, 16}} {
		b.Run(fmt.Sprintf("width=%d/depth=%d", size.width, size.depth), func(b *testing.B) {
			g := benchmarkLayeredSelection(size.width, size.depth)
			b.ReportAllocs()
			var result *Result
			for b.Loop() {
				var err error
				result, err = Run(g, nil)
				if err != nil {
					b.Fatal(err)
				}
			}
			if got, want := len(result.ResolvedGraph), 3+size.width*size.depth; got != want {
				b.Fatalf("selected %d modules, want %d", got, want)
			}
			for key := range result.ResolvedGraph {
				if key != g.RootKey && key.Name != "request_1" && key.Name != "request_2" && key.Version != "2.0" {
					b.Fatalf("selected %s instead of version 2.0", key)
				}
			}
			b.ReportMetric(float64(len(g.Modules)), "candidates/op")
		})
	}
}
