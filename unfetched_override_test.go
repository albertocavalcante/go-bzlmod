package gobzlmod

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestParseSourceOverrideLocations(t *testing.T) {
	info, err := ParseModuleContent(`module(name = "root", version = "1.0")
git_override(module_name = "alpha", remote = "https://example.com/alpha.git", commit = "0123abcd", tag = "v1", branch = "main", strip_prefix = "src")
archive_override(module_name = "beta", url = "https://example.com/beta.tar.gz", urls = ["https://mirror.example.com/beta.tar.gz"], integrity = "sha256-AAAA", strip_prefix = "beta-1")
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Override{
		{Type: "git", ModuleName: "alpha", Remote: "https://example.com/alpha.git", Commit: "0123abcd", Tag: "v1", Branch: "main", StripPrefix: "src"},
		{Type: "archive", ModuleName: "beta", URLs: []string{"https://example.com/beta.tar.gz", "https://mirror.example.com/beta.tar.gz"}, Integrity: "sha256-AAAA", StripPrefix: "beta-1"},
	}
	if !reflect.DeepEqual(info.Overrides, want) {
		t.Errorf("Overrides = %+v\nwant %+v", info.Overrides, want)
	}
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
			override:   `git_override(module_name="alpha", remote="https://example.com/alpha.git", commit="0123abcd", strip_prefix="src")`,
			wantSource: SourceInfo{Type: "git_repository", Remote: "https://example.com/alpha.git", Commit: "0123abcd", StripPrefix: "src"},
		},
		{
			name:       "archive",
			override:   `archive_override(module_name="alpha", urls=["https://example.com/alpha.tar.gz", "https://mirror.example.com/alpha.tar.gz"], integrity="sha256-AAAA")`,
			wantSource: SourceInfo{Type: "archive", URL: "https://example.com/alpha.tar.gz", Integrity: "sha256-AAAA"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0") + discoveryDep("beta", "1.0") + tt.override
			resolve := func(opts ...Option) (*ResolutionList, error) {
				opts = append(opts, WithRegistries("http://registry.test"), WithHTTPClient(discoveryHTTPClient(files, nil)), WithRegistryTrace())
				return Resolve(context.Background(), ContentSource(root), opts...)
			}

			if _, err := resolve(); !errors.Is(err, errors.ErrUnsupported) {
				t.Fatalf("without the option: err = %v, want errors.ErrUnsupported", err)
			}

			result, err := resolve(WithUnfetchedSourceOverrides())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range result.Modules {
				got = append(got, fmt.Sprintf("%s@%s unknown=%v deps=%v", m.Name, m.Version, m.DependenciesUnknown, m.DependencyKeys))
			}
			want := []string{
				"alpha@ unknown=true deps=[]",
				"beta@1.0 unknown=false deps=[gamma@1.0]",
				"gamma@1.0 unknown=false deps=[]",
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("modules = %q\nwant %q", got, want)
			}
			if alpha := result.Module("alpha"); alpha.Source == nil || *alpha.Source != tt.wantSource {
				t.Errorf("alpha.Source = %+v, want %+v", alpha.Source, tt.wantSource)
			}
			wantWarnings := []string{"alpha: " + tt.name + "_override source was not fetched; its dependencies are unknown"}
			if !reflect.DeepEqual(result.Warnings, wantWarnings) {
				t.Errorf("Warnings = %q, want %q", result.Warnings, wantWarnings)
			}
		})
	}
}
