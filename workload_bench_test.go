package gobzlmod

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// Parse distinct dependencies, with and without earlier scalar bindings. The
// module file is generated once; only declaration extraction is timed.
func BenchmarkParseModuleScaling(b *testing.B) {
	for _, count := range []int{16, 128, 512} {
		for _, constants := range []bool{false, true} {
			kind := "literal"
			if constants {
				kind = "constant"
			}
			b.Run(fmt.Sprintf("%s/deps=%d", kind, count), func(b *testing.B) {
				var src strings.Builder
				src.WriteString("module(name = \"root\", version = \"1.0.0\")\n")
				if constants {
					src.WriteString("MAJOR = \"1.\"\nVERSION = MAJOR + \"2.3\"\n")
				}
				for i := range count {
					if constants {
						fmt.Fprintf(&src, "NAME_%d = \"dep_%04d\"\nbazel_dep(name = NAME_%d, version = VERSION)\n", i, i, i)
					} else {
						fmt.Fprintf(&src, "bazel_dep(name = \"dep_%04d\", version = \"1.2.3\")\n", i)
					}
				}
				content := src.String()
				b.SetBytes(int64(len(content)))
				b.ReportAllocs()
				var info *ModuleInfo
				for b.Loop() {
					var err error
					info, err = ParseModuleContent(content)
					if err != nil {
						b.Fatal(err)
					}
				}
				if len(info.Dependencies) != count {
					b.Fatalf("parsed %d dependencies, want %d", len(info.Dependencies), count)
				}
				for i, dep := range info.Dependencies {
					if dep.Name != fmt.Sprintf("dep_%04d", i) || dep.Version != "1.2.3" {
						b.Fatalf("unexpected dependency %d: %+v", i, dep)
					}
				}
			})
		}
	}
}

// BenchmarkResolvedSyntaxNesting exercises the complete parsing and constant
// resolution path on nested expressions that must remain unevaluated.
func BenchmarkResolvedSyntaxNesting(b *testing.B) {
	for _, depth := range []int{128, 1024, 4096} {
		b.Run(fmt.Sprintf("depth=%d", depth), func(b *testing.B) {
			content := []byte("bazel_dep(name = 'a', version = " +
				strings.Repeat("'{}'.format(", depth) + "compute()" +
				strings.Repeat(")", depth) + ")\n")
			b.SetBytes(int64(len(content)))
			b.ReportAllocs()
			var file *build.File
			for b.Loop() {
				var err error
				file, err = ResolvedSyntax("MODULE.bazel", content)
				if err != nil {
					b.Fatal(err)
				}
			}
			if file == nil || len(file.Stmt) != 1 {
				b.Fatalf("expected one dependency statement, got %v", file)
			}
			call, ok := file.Stmt[0].(*build.CallExpr)
			if !ok || len(call.List) != 2 {
				b.Fatalf("unexpected dependency statement: %v", file.Stmt)
			}
			arg, ok := call.List[1].(*build.AssignExpr)
			if !ok {
				b.Fatal("expected a version keyword argument")
			}
			if _, computed := arg.RHS.(*build.CallExpr); !computed {
				b.Fatal("nested computed version was replaced with a literal")
			}
		})
	}
}

// benchmarkRegistry serves a fixed index with no sockets, DNS, or HTTP server
// scheduling. A miss fails loudly rather than inventing a module response.
type benchmarkRegistry struct {
	files    map[string]string
	requests atomic.Int64
}

func (r *benchmarkRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests.Add(1)
	if req.Method != http.MethodGet || req.URL.Host != "registry.example" {
		return nil, fmt.Errorf("unexpected registry request: %s %s", req.Method, req.URL)
	}
	content, ok := r.files[req.URL.Path]
	if !ok {
		return nil, fmt.Errorf("missing benchmark fixture for %s", req.URL.Path)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(content)),
		Request:    req,
	}, nil
}

// Each pair of direct dependencies requests different versions of a shared
// library. Every library depends on a common base, creating real fan-in and
// requiring selection to discard the older shared version.
func benchmarkResolutionFixture(pairs int) (string, map[string]string) {
	files := make(map[string]string, 4*pairs+1)
	addModule := func(name, version, deps string) {
		path := fmt.Sprintf("/modules/%s/%s/MODULE.bazel", name, version)
		files[path] = fmt.Sprintf("module(name = %q, version = %q)\n%s", name, version, deps)
	}
	dependency := func(name, version string) string {
		return fmt.Sprintf("bazel_dep(name = %q, version = %q)\n", name, version)
	}
	var root strings.Builder
	root.WriteString("module(name = \"root\", version = \"1.0.0\")\n")
	addModule("base", "1.0.0", "")
	for i := range pairs {
		shared := fmt.Sprintf("shared_%04d", i)
		for _, version := range []string{"1.0.0", "2.0.0"} {
			parent := fmt.Sprintf("parent_%04d_%c", i, version[0])
			root.WriteString(dependency(parent, "1.0.0"))
			addModule(parent, "1.0.0", dependency(shared, version))
			addModule(shared, version, dependency("base", "1.0.0"))
		}
	}
	return root.String(), files
}

func checkBenchmarkResolution(b *testing.B, result *ResolutionList, pairs int) {
	b.Helper()
	wantModules := 3*pairs + 1
	if len(result.Modules) != wantModules || result.Summary.TotalModules != wantModules {
		b.Fatalf("got %d modules (summary %d), want %d", len(result.Modules), result.Summary.TotalModules, wantModules)
	}
	for i := range pairs {
		name := fmt.Sprintf("shared_%04d", i)
		module := result.Module(name)
		if module == nil || module.Version != "2.0.0" {
			b.Fatalf("%s: expected selected version 2.0.0, got %+v", name, module)
		}
	}
	if result.Graph == nil || len(result.Graph.Modules) != wantModules+1 {
		b.Fatal("expected graph with selected modules and root")
	}
}

func BenchmarkResolveSharedVersions(b *testing.B) {
	for _, pairs := range []int{8, 32, 128} {
		src, files := benchmarkResolutionFixture(pairs)
		for _, warm := range []bool{false, true} {
			kind := "cold"
			if warm {
				kind = "warm"
			}
			b.Run(fmt.Sprintf("%s/pairs=%d", kind, pairs), func(b *testing.B) {
				transport := &benchmarkRegistry{files: files}
				opts := ResolutionOptions{
					Registries: []string{"https://registry.example"},
					HTTPClient: &http.Client{Transport: transport},
				}
				if warm {
					opts.Cache = NewMemoryCache()
				}
				ctx := context.Background()
				result, err := ResolveContent(ctx, src, opts)
				if err != nil {
					b.Fatal(err)
				}
				checkBenchmarkResolution(b, result, pairs)
				if got := transport.requests.Swap(0); got != int64(len(files)) {
					b.Fatalf("initial requests = %d, want %d", got, len(files))
				}
				b.ReportAllocs()
				for b.Loop() {
					result, err = ResolveContent(ctx, src, opts)
					if err != nil {
						b.Fatal(err)
					}
				}
				checkBenchmarkResolution(b, result, pairs)
				requests := transport.requests.Load()
				wantRequests := int64(len(files)) * int64(b.N)
				if warm {
					wantRequests = 0
				}
				if requests != wantRequests {
					b.Fatalf("transport requests = %d, want %d", requests, wantRequests)
				}
				b.ReportMetric(float64(requests)/float64(b.N), "requests/op")
				b.ReportMetric(float64(len(result.Modules)), "modules/op")
			})
		}
	}
}
