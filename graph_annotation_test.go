package gobzlmod

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/albertocavalcante/go-bzlmod/graph"
)

func TestResolveGraphRecordsRequestsAndDevModules(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0"),
		"/modules/alpha/2.0/MODULE.bazel": discoveryModule("alpha", "2.0"),
		"/modules/beta/1.0/MODULE.bazel":  discoveryModule("beta", "1.0") + discoveryDep("alpha", "2.0"),
		"/modules/tool/1.0/MODULE.bazel":  discoveryModule("tool", "1.0") + discoveryDep("alpha", "1.0"),
	}
	root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") + discoveryDep("beta", "1.0") +
		`bazel_dep(name="tool", version="1.0", dev_dependency=True)` + "\n"
	result, err := Resolve(context.Background(), ContentSource(root), WithDevDeps(),
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err != nil {
		t.Fatal(err)
	}
	k := func(name, version string) graph.ModuleKey { return graph.ModuleKey{Name: name, Version: version} }

	alpha := result.Graph.Get(k("alpha", "2.0"))
	want := map[graph.ModuleKey]string{k("root", "1.0"): "1.0", k("beta", "1.0"): "2.0", k("tool", "1.0"): "1.0"}
	if !reflect.DeepEqual(alpha.RequestedVersions, want) {
		t.Errorf("alpha@2.0 RequestedVersions = %v, want %v", alpha.RequestedVersions, want)
	}
	dev := map[string]bool{}
	for key, node := range result.Graph.Modules {
		dev[key.String()] = node.DevDependency
	}
	wantDev := map[string]bool{"root@1.0": false, "alpha@2.0": false, "beta@1.0": false, "tool@1.0": true}
	if !reflect.DeepEqual(dev, wantDev) {
		t.Errorf("DevDependency = %v, want %v", dev, wantDev)
	}

	explanation, err := result.Graph.Explain("alpha")
	if err != nil {
		t.Fatal(err)
	}
	var chains []string
	for _, chain := range explanation.DependencyChains {
		chains = append(chains, chain.String())
	}
	slices.Sort(chains)
	wantChains := []string{
		"root@1.0 -> alpha@2.0 (requested 1.0)",
		"root@1.0 -> beta@1.0 -> alpha@2.0 (requested 2.0)",
		"root@1.0 -> tool@1.0 -> alpha@2.0 (requested 1.0)",
	}
	if !slices.Equal(chains, wantChains) {
		t.Errorf("Explain chains = %q, want %q", chains, wantChains)
	}
}

func TestResolveGraphRequestsKeepDeclaredVersionUnderOverride(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0"),
		"/modules/alpha/2.0/MODULE.bazel": discoveryModule("alpha", "2.0"),
	}
	root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") +
		`single_version_override(module_name="alpha", version="2.0")` + "\n"
	result, err := Resolve(context.Background(), ContentSource(root),
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err != nil {
		t.Fatal(err)
	}
	alpha := result.Graph.Get(graph.ModuleKey{Name: "alpha", Version: "2.0"})
	want := map[graph.ModuleKey]string{{Name: "root", Version: "1.0"}: "1.0"}
	if alpha == nil || !reflect.DeepEqual(alpha.RequestedVersions, want) {
		t.Errorf("alpha@2.0 = %+v, want RequestedVersions %v", alpha, want)
	}
}
