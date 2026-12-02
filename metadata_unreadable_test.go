package gobzlmod

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A metadata.json that cannot be read or parsed leaves the module unchecked,
// with its MetadataError set and Bazel's warning, and resolution continues; a
// missing or blank one yanks nothing and says nothing, as in Bazel
// (YankedVersionsFunction and IndexRegistry.getYankedVersions and grabJson,
// Bazel 9.3.3). The registry URL's credentials never show, even where a
// transport's own message holds the request URL.
func TestUnreadableMetadataWarns(t *testing.T) {
	files := map[string]string{
		"/modules/absent/1.0/MODULE.bazel":    discoveryModule("absent", "1.0"),
		"/modules/blank/1.0/MODULE.bazel":     discoveryModule("blank", "1.0"),
		"/modules/blank/metadata.json":        " \n\t",
		"/modules/failing/1.0/MODULE.bazel":   discoveryModule("failing", "1.0"),
		"/modules/malformed/1.0/MODULE.bazel": discoveryModule("malformed", "1.0"),
		"/modules/malformed/metadata.json":    `{"versions": [`,
		"/modules/proxied/1.0/MODULE.bazel":   discoveryModule("proxied", "1.0"),
	}
	serve := discoveryHTTPClient(files, nil).Transport
	client := &http.Client{Transport: &roundTripperFunc{fn: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/modules/failing/metadata.json":
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		case "/modules/proxied/metadata.json":
			return nil, fmt.Errorf("proxy refused %s", r.URL)
		}
		return serve.RoundTrip(r)
	}}}
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("absent", "1.0") + discoveryDep("blank", "1.0") +
		discoveryDep("failing", "1.0") + discoveryDep("malformed", "1.0") + discoveryDep("proxied", "1.0"))

	list, err := Resolve(context.Background(), root, WithRegistries("http://user:secret@registry.test"), WithHTTPClient(client),
		WithYankedCheck(true), WithYankedBehavior(YankedVersionError))
	if err != nil {
		t.Fatal(err)
	}

	got := make(map[string]string)
	for i := range list.Modules {
		got[list.Modules[i].Name] = list.Modules[i].MetadataError
	}
	failing := "registry returned status 500 for http://registry.test/modules/failing/metadata.json"
	malformed := "parse metadata for malformed: unexpected end of JSON input"
	proxied := `Get "http://registry.test/modules/proxied/metadata.json": proxy refused http://registry.test/modules/proxied/metadata.json`
	want := map[string]string{"absent": "", "blank": "", "failing": failing, "malformed": malformed, "proxied": proxied}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MetadataError by module = %q, want %q", got, want)
	}
	wantWarnings := []string{
		"Could not read metadata file for module failing from registry http://registry.test: " + failing,
		"Could not read metadata file for module malformed from registry http://registry.test: " + malformed,
		"Could not read metadata file for module proxied from registry http://registry.test: " + proxied,
	}
	if !reflect.DeepEqual(list.Warnings, wantWarnings) {
		t.Errorf("Warnings = %q, want %q", list.Warnings, wantWarnings)
	}
}

// Bazel keys the yanked versions it reads by module and registry, so two
// selected versions of one module give one warning, though both are marked.
func TestUnreadableMetadataWarnsOncePerModule(t *testing.T) {
	files := map[string]string{
		"/modules/a/1.0/MODULE.bazel":     discoveryModule("a", "1.0") + discoveryDep("multi", "2.0"),
		"/modules/multi/1.0/MODULE.bazel": discoveryModule("multi", "1.0"),
		"/modules/multi/2.0/MODULE.bazel": discoveryModule("multi", "2.0"),
		"/modules/multi/metadata.json":    "not json",
	}
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("a", "1.0") + discoveryDep("multi", "1.0") +
		`multiple_version_override(module_name = "multi", versions = ["1.0", "2.0"])` + "\n")

	list, err := Resolve(context.Background(), root, WithRegistries("http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(files, nil)), WithYankedCheck(true))
	if err != nil {
		t.Fatal(err)
	}

	var marked []string
	for i := range list.Modules {
		if list.Modules[i].MetadataError != "" {
			marked = append(marked, list.Modules[i].Name+"@"+list.Modules[i].Version)
		}
	}
	if want := []string{"multi@1.0", "multi@2.0"}; !reflect.DeepEqual(marked, want) {
		t.Errorf("modules with MetadataError = %q, want %q", marked, want)
	}
	if len(list.Warnings) != 1 || !strings.HasPrefix(list.Warnings[0], "Could not read metadata file for module multi ") {
		t.Errorf("Warnings = %q, want one for multi", list.Warnings)
	}
}

// A file registry follows the same rule: a missing or blank metadata.json is
// silent, an unparseable one is reported.
func TestUnreadableLocalMetadataWarns(t *testing.T) {
	dir := t.TempDir()
	for path, content := range map[string]string{
		"modules/absent/1.0/MODULE.bazel":    discoveryModule("absent", "1.0"),
		"modules/blank/1.0/MODULE.bazel":     discoveryModule("blank", "1.0"),
		"modules/blank/metadata.json":        "\n",
		"modules/malformed/1.0/MODULE.bazel": discoveryModule("malformed", "1.0"),
		"modules/malformed/metadata.json":    "not json",
	} {
		path = filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("absent", "1.0") +
		discoveryDep("blank", "1.0") + discoveryDep("malformed", "1.0"))

	list, err := Resolve(context.Background(), root, WithRegistries(pathToFileURL(dir)), WithYankedCheck(true))
	if err != nil {
		t.Fatal(err)
	}

	if list.Modules[0].MetadataError != "" || list.Modules[1].MetadataError != "" ||
		!strings.HasPrefix(list.Modules[2].MetadataError, "parse local metadata ") {
		t.Errorf("MetadataError = %q, %q, %q; want none for absent and blank, a parse error for malformed",
			list.Modules[0].MetadataError, list.Modules[1].MetadataError, list.Modules[2].MetadataError)
	}
	if len(list.Warnings) != 1 || !strings.HasPrefix(list.Warnings[0], "Could not read metadata file for module malformed from registry file://") {
		t.Errorf("Warnings = %q, want one for malformed", list.Warnings)
	}
}
