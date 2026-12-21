package gobzlmod

import (
	"context"
	"errors"
	"strings"
	"testing"

	lockpkg "github.com/albertocavalcante/go-bzlmod/lockfile"
)

// An allowed yanked version stays marked, with its reason, but neither
// fails resolution nor counts as yanked, and the lockfile records it, as
// Bazel records selected yanked versions it was told to allow.
func TestAllowedYankedVersionStaysMarked(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0"),
		"/modules/alpha/metadata.json":    `{"versions": ["1.0"], "yanked_versions": {"1.0": "broken build"}}`,
	}
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0"))
	opts := func(allowed ...string) []Option {
		return []Option{
			WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)),
			WithYankedCheck(true), WithYankedBehavior(YankedVersionError), WithAllowedYankedVersions(allowed...),
		}
	}

	_, err := Resolve(context.Background(), root, opts()...)
	var yankedErr *YankedVersionsError
	if !errors.As(err, &yankedErr) || len(yankedErr.Modules) != 1 || yankedErr.Modules[0].YankReason != "broken build" {
		t.Fatalf("not allowed: got %v, want a YankedVersionsError for alpha@1.0", err)
	}

	// Only allowed versions are recorded, as in Bazel's lockfile; a yanked
	// version kept by a warning is not.
	warned, err := Resolve(context.Background(), root, append(opts(), WithYankedBehavior(YankedVersionWarn))...)
	if err != nil {
		t.Fatal(err)
	}
	if m := warned.Modules[0]; !m.Yanked || m.YankAllowed || len(warned.Warnings) != 1 {
		t.Errorf("warned: module %+v, warnings %q; want yanked, not allowed, one warning", m, warned.Warnings)
	}
	if warned.ToLockfile().IsYankedVersionAllowed(lockpkg.ModuleKey{Name: "alpha", Version: "1.0"}) {
		t.Error("warned: the lockfile records alpha@1.0 as allowed")
	}

	for _, allowed := range []string{"alpha@1.0", "all"} {
		list, err := Resolve(context.Background(), root, opts(allowed)...)
		if err != nil {
			t.Fatalf("allowed %s: %v", allowed, err)
		}
		m := list.Modules[0]
		if !m.Yanked || !m.YankAllowed || m.YankReason != "broken build" || list.Summary.YankedModules != 0 {
			t.Errorf("allowed %s: module %+v, YankedModules %d; want yanked, allowed, reason kept, none counted", allowed, m, list.Summary.YankedModules)
		}
		if !list.ToLockfile().IsYankedVersionAllowed(lockpkg.ModuleKey{Name: "alpha", Version: "1.0"}) {
			t.Errorf("allowed %s: the lockfile does not record alpha@1.0", allowed)
		}
	}
}

func TestAllowedYankedVersionsNormalizeAndSplitBazelFlags(t *testing.T) {
	files := map[string]string{
		"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0"),
		"/modules/alpha/metadata.json":    `{"versions":["1.0"],"yanked_versions":{"1.0":"broken"}}`,
	}
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0"))
	result, err := Resolve(context.Background(), root,
		WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)),
		WithYankedCheck(true), WithYankedBehavior(YankedVersionError),
		WithAllowedYankedVersions("unused@2.0,alpha@1.0+build", ""))
	if err != nil {
		t.Fatal(err)
	}
	if m := result.Module("alpha"); m == nil || !m.YankAllowed {
		t.Fatalf("module = %+v, want allowed yanked version", m)
	}

	for _, flag := range []string{"missing-version", "bad/name@1", "alpha@bad/version"} {
		t.Run(flag, func(t *testing.T) {
			if _, err := Resolve(context.Background(), root,
				WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(nil, nil)),
				WithAllowedYankedVersions(flag)); err == nil || !strings.Contains(err.Error(), "invalid allowed yanked version") {
				t.Fatalf("err = %v, want invalid flag before discovery", err)
			}
		})
	}
}
