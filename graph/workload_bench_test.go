package graph

import (
	"fmt"
	"testing"
)

// Each layer branches into two modules and reconverges before the next
// layer. The graph has 3*diamonds+1 nodes but 2^diamonds simple paths.
func benchmarkDiamondGraph(diamonds int) (*Graph, ModuleKey) {
	join := func(i int) ModuleKey { return ModuleKey{Name: fmt.Sprintf("join_%04d", i), Version: "1.0"} }
	modules := make([]SimpleModule, 0, 3*diamonds+1)
	for i := range diamonds {
		left := ModuleKey{Name: fmt.Sprintf("left_%04d", i), Version: "1.0"}
		right := ModuleKey{Name: fmt.Sprintf("right_%04d", i), Version: "1.0"}
		modules = append(modules,
			SimpleModule{Name: join(i).Name, Version: "1.0", Dependencies: []ModuleKey{left, right}},
			SimpleModule{Name: left.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
			SimpleModule{Name: right.Name, Version: "1.0", Dependencies: []ModuleKey{join(i + 1)}},
		)
	}
	modules = append(modules, SimpleModule{Name: join(diamonds).Name, Version: "1.0"})
	return Build(join(0), modules), join(diamonds)
}

func BenchmarkGraphBoundedPaths(b *testing.B) {
	const limit = 16
	for _, query := range []struct {
		name  string
		sizes []int
		run   func(*Graph, ModuleKey, ModuleKey, int) ([][]ModuleKey, bool)
	}{
		{"shortest", []int{8, 32, 128}, (*Graph).ShortestPaths},
		{"all", []int{8, 16, 32}, (*Graph).AllPathsLimit},
	} {
		for _, diamonds := range query.sizes {
			b.Run(fmt.Sprintf("%s/diamonds=%d", query.name, diamonds), func(b *testing.B) {
				g, target := benchmarkDiamondGraph(diamonds)
				b.ReportAllocs()
				var paths [][]ModuleKey
				var complete bool
				for b.Loop() {
					paths, complete = query.run(g, g.Root, target, limit)
				}
				if complete || len(paths) != limit {
					b.Fatalf("got %d paths (complete=%v), want %d truncated paths", len(paths), complete, limit)
				}
				for _, path := range paths {
					if len(path) != 2*diamonds+1 || path[0] != g.Root || path[len(path)-1] != target {
						b.Fatalf("invalid path: %v", path)
					}
				}
				b.ReportMetric(float64(len(paths)), "paths/op")
			})
		}
	}
}
