package gobzlmod

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseSourceOverrideLocations(t *testing.T) {
	info, err := ParseModuleContent(`module(name = "root", version = "1.0")
git_override(module_name = "alpha", remote = "https://example.com/alpha.git", commit = "0123abcd", tag = "v1", branch = "main", strip_prefix = "src")
archive_override(module_name = "beta", url = "https://example.com/beta.tar.gz", urls = ["https://mirror.example.com/beta.tar.gz"], integrity = "sha256-AAAA", strip_prefix = "beta-1")
archive_override(module_name = "gamma", urls = ["https://example.com/gamma.zip"], sha256 = "8ed3f6ad685b959ead7022518e1af76cd816f8e8ec7ccdda1ed4018e8f2223f8")
archive_override(module_name = "delta", urls = ["https://example.com/delta.zip"], sha256 = "not-hex")
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Override{
		{Type: "git", ModuleName: "alpha", Remote: "https://example.com/alpha.git", Commit: "0123abcd", Tag: "v1", Branch: "main", StripPrefix: "src"},
		{Type: "archive", ModuleName: "beta", URLs: []string{"https://example.com/beta.tar.gz", "https://mirror.example.com/beta.tar.gz"}, Integrity: "sha256-AAAA", StripPrefix: "beta-1"},
		{Type: "archive", ModuleName: "gamma", URLs: []string{"https://example.com/gamma.zip"}, Integrity: "sha256-jtP2rWhblZ6tcCJRjhr3bNgW+OjsfM3aHtQBjo8iI/g="},
		{Type: "archive", ModuleName: "delta", URLs: []string{"https://example.com/delta.zip"}},
	}
	if !reflect.DeepEqual(info.Overrides, want) {
		t.Errorf("Overrides = %+v\nwant %+v", info.Overrides, want)
	}
}

func TestComputedSourceOverrideFieldsAreUnsupported(t *testing.T) {
	for directive, fields := range map[string][]string{
		"git_override":     {"remote", "commit", "tag", "branch", "strip_prefix"},
		"archive_override": {"url", "urls", "integrity", "sha256", "strip_prefix"},
	} {
		for _, field := range fields {
			t.Run(directive+"/"+field, func(t *testing.T) {
				content := fmt.Sprintf("%s(module_name=\"alpha\", %s=compute())", directive, field)
				_, err := ParseRootModuleContent(content)
				var unsupported *UnsupportedInputError
				if !errors.As(err, &unsupported) || unsupported.Directive != directive || unsupported.Attribute != field {
					t.Fatalf("%s: got %v, want unsupported %s.%s", content, err, directive, field)
				}
			})
		}
	}
	_, err := ParseRootModuleContent(`archive_override(module_name="alpha", urls=["literal", compute()])`)
	var unsupported *UnsupportedInputError
	if !errors.As(err, &unsupported) || unsupported.Attribute != "urls" {
		t.Fatalf("partially computed URL sequence was silently accepted: %v", err)
	}
}

func TestLiteralTupleSequenceArguments(t *testing.T) {
	info, err := ParseRootModuleContent(`module(name="root", bazel_compatibility=(">=8.0.0",))
multiple_version_override(module_name="alpha", versions=("1.0", "2.0"))
archive_override(module_name="beta", urls=("https://example.com/beta.tar.gz",))
`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(info.BazelCompatibility, []string{">=8.0.0"}) ||
		!reflect.DeepEqual(info.Overrides[0].Versions, []string{"1.0", "2.0"}) ||
		!reflect.DeepEqual(info.Overrides[1].URLs, []string{"https://example.com/beta.tar.gz"}) {
		t.Fatalf("unexpected literal sequence values %+v", info)
	}
}

func unfetchedWarning(name, kind string) string {
	return name + ": " + kind + "_override source was not fetched; its dependencies are unknown, " +
		"so other modules may be listed at lower versions than Bazel selects"
}

// resolveUnfetched resolves root against files, with registry tracing.
func resolveUnfetched(t *testing.T, root string, files map[string]string, opts ...Option) (*ResolutionList, error) {
	t.Helper()
	opts = append(opts, WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)), WithRegistryTrace())
	return Resolve(context.Background(), ContentSource(root), opts...)
}

func moduleSummary(result *ResolutionList) []string {
	var got []string
	for _, m := range result.Modules {
		got = append(got, fmt.Sprintf("%s@%s unknown=%v deps=%v", m.Name, m.Version, m.DependenciesUnknown, m.DependencyKeys))
	}
	return got
}

func TestUnfetchedSourceOverrides(t *testing.T) {
	files := map[string]string{
		"/modules/beta/1.0/MODULE.bazel":  discoveryModule("beta", "1.0") + discoveryDep("gamma", "1.0"),
		"/modules/beta/1.0/source.json":   `{"url": "https://example.com/beta.tar.gz", "integrity": "sha256-BBBB"}`,
		"/modules/gamma/1.0/MODULE.bazel": discoveryModule("gamma", "1.0"),
		"/modules/gamma/1.0/source.json":  `{"url": "https://example.com/gamma.tar.gz", "integrity": "sha256-CCCC"}`,
	}
	tests := []struct {
		name, override string
		wantSource     SourceInfo
	}{
		{
			name:       "git",
			override:   `git_override(module_name="alpha", remote="https://example.com/alpha.git", commit="0123abcd", tag="v1", branch="main", strip_prefix="src")`,
			wantSource: SourceInfo{Type: "git_repository", Remote: "https://example.com/alpha.git", Commit: "0123abcd", Tag: "v1", Branch: "main", StripPrefix: "src"},
		},
		{
			name:       "archive",
			override:   `archive_override(module_name="alpha", urls=["https://example.com/alpha.tar.gz", "https://mirror.example.com/alpha.tar.gz"], integrity="sha256-AAAA", strip_prefix="alpha-1")`,
			wantSource: SourceInfo{Type: "archive", URL: "https://example.com/alpha.tar.gz", Integrity: "sha256-AAAA", StripPrefix: "alpha-1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") + discoveryDep("beta", "1.0") + tt.override

			if _, err := resolveUnfetched(t, root, files); !errors.Is(err, errors.ErrUnsupported) {
				t.Fatalf("without the option: err = %v, want errors.ErrUnsupported", err)
			}

			result, err := resolveUnfetched(t, root, files, WithUnfetchedSourceOverrides())
			if err != nil {
				t.Fatal(err)
			}
			want := []string{
				"alpha@ unknown=true deps=[]",
				"beta@1.0 unknown=false deps=[gamma@1.0]",
				"gamma@1.0 unknown=false deps=[]",
			}
			if got := moduleSummary(result); !reflect.DeepEqual(got, want) {
				t.Errorf("modules = %q\nwant %q", got, want)
			}
			if alpha := result.Module("alpha"); alpha.Source == nil || *alpha.Source != tt.wantSource {
				t.Errorf("alpha.Source = %+v, want %+v", alpha.Source, tt.wantSource)
			}
			if want := []string{unfetchedWarning("alpha", tt.name)}; !reflect.DeepEqual(result.Warnings, want) {
				t.Errorf("Warnings = %q, want %q", result.Warnings, want)
			}
		})
	}
}

func TestUnfetchedSourceOverridesWarnInNameOrder(t *testing.T) {
	root := discoveryModule("root", "1.0") + discoveryDep("zeta", "1.0") + discoveryDep("alpha", "1.0") +
		`git_override(module_name="zeta", remote="https://example.com/zeta.git", commit="1")` +
		"\n" + `archive_override(module_name="alpha", urls=["https://example.com/alpha.zip"])`
	for range 5 {
		result, err := resolveUnfetched(t, root, nil, WithUnfetchedSourceOverrides())
		if err != nil {
			t.Fatal(err)
		}
		want := []string{unfetchedWarning("alpha", "archive"), unfetchedWarning("zeta", "git")}
		if !reflect.DeepEqual(result.Warnings, want) {
			t.Fatalf("Warnings = %q, want %q", result.Warnings, want)
		}
		if want := []string{"alpha", "zeta"}; !reflect.DeepEqual(result.UnfetchedOverrides, want) {
			t.Fatalf("UnfetchedOverrides = %q, want %q", result.UnfetchedOverrides, want)
		}
	}
}

// A stub reachable only through a module that selection prunes still
// took part in selection, so it must still be reported.
func TestUnfetchedSourceOverridePrunedStillWarns(t *testing.T) {
	files := map[string]string{
		"/modules/x/1.0/MODULE.bazel": discoveryModule("x", "1.0") + discoveryDep("alpha", "1.0"),
		"/modules/x/2.0/MODULE.bazel": discoveryModule("x", "2.0"),
		"/modules/x/2.0/source.json":  `{"url": "https://example.com/x.tar.gz"}`,
		"/modules/y/1.0/MODULE.bazel": discoveryModule("y", "1.0") + discoveryDep("x", "2.0"),
		"/modules/y/1.0/source.json":  `{"url": "https://example.com/y.tar.gz"}`,
	}
	root := discoveryModule("root", "1.0") + discoveryDep("x", "1.0") + discoveryDep("y", "1.0") +
		`git_override(module_name="alpha", remote="https://example.com/alpha.git", commit="1")`

	if _, err := resolveUnfetched(t, root, files); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("without the option: err = %v, want errors.ErrUnsupported", err)
	}
	result, err := resolveUnfetched(t, root, files, WithUnfetchedSourceOverrides())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"x@2.0 unknown=false deps=[]", "y@1.0 unknown=false deps=[x@2.0]"}
	if got := moduleSummary(result); !reflect.DeepEqual(got, want) {
		t.Errorf("modules = %q\nwant %q", got, want)
	}
	if want := []string{unfetchedWarning("alpha", "git")}; !reflect.DeepEqual(result.Warnings, want) {
		t.Errorf("Warnings = %q, want %q", result.Warnings, want)
	}
	if want := []string{"alpha"}; !reflect.DeepEqual(result.UnfetchedOverrides, want) {
		t.Errorf("UnfetchedOverrides = %q, want %q", result.UnfetchedOverrides, want)
	}
}

func TestUnfetchedSourceOverridesLeaveLocalPathsAlone(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "MODULE.bazel"), []byte(discoveryModule("alpha", "0.0")+discoveryDep("gamma", "1.0")), 0o600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"/modules/gamma/1.0/MODULE.bazel": discoveryModule("gamma", "1.0"),
		"/modules/gamma/1.0/source.json":  `{"url": "https://example.com/gamma.tar.gz"}`,
	}
	root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") +
		fmt.Sprintf("local_path_override(module_name=\"alpha\", path=%q)", filepath.ToSlash(dir))

	result, err := resolveUnfetched(t, root, files, WithUnfetchedSourceOverrides())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha@ unknown=false deps=[gamma@1.0]", "gamma@1.0 unknown=false deps=[]"}
	if got := moduleSummary(result); !reflect.DeepEqual(got, want) {
		t.Errorf("modules = %q\nwant %q", got, want)
	}
	if len(result.Warnings) != 0 || len(result.UnfetchedOverrides) != 0 {
		t.Errorf("Warnings = %q, UnfetchedOverrides = %q, want none", result.Warnings, result.UnfetchedOverrides)
	}
}
