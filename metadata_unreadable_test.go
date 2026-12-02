package gobzlmod

import (
	"context"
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
// missing one yanks nothing and says nothing, as in Bazel
// (YankedVersionsFunction and IndexRegistry.getYankedVersions, Bazel 9.3.3).
func TestUnreadableMetadataWarns(t *testing.T) {
	files := map[string]string{
		"/modules/absent/1.0/MODULE.bazel":    discoveryModule("absent", "1.0"),
		"/modules/failing/1.0/MODULE.bazel":   discoveryModule("failing", "1.0"),
		"/modules/malformed/1.0/MODULE.bazel": discoveryModule("malformed", "1.0"),
		"/modules/malformed/metadata.json":    `{"versions": [`,
	}
	serve := discoveryHTTPClient(files, nil).Transport
	client := &http.Client{Transport: &roundTripperFunc{fn: func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/modules/failing/metadata.json" {
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return serve.RoundTrip(r)
	}}}
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("absent", "1.0") +
		discoveryDep("failing", "1.0") + discoveryDep("malformed", "1.0"))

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
	if want := map[string]string{"absent": "", "failing": failing, "malformed": malformed}; !reflect.DeepEqual(got, want) {
		t.Errorf("MetadataError by module = %q, want %q", got, want)
	}
	wantWarnings := []string{
		"Could not read metadata file for module failing from registry http://registry.test: " + failing,
		"Could not read metadata file for module malformed from registry http://registry.test: " + malformed,
	}
	if !reflect.DeepEqual(list.Warnings, wantWarnings) {
		t.Errorf("Warnings = %q, want %q", list.Warnings, wantWarnings)
	}
}

// A file registry follows the same rule: no metadata.json is silent, an
// unparseable one is reported.
func TestUnreadableLocalMetadataWarns(t *testing.T) {
	dir := t.TempDir()
	for path, content := range map[string]string{
		"modules/absent/1.0/MODULE.bazel":    discoveryModule("absent", "1.0"),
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
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("absent", "1.0") + discoveryDep("malformed", "1.0"))

	list, err := Resolve(context.Background(), root, WithRegistries(pathToFileURL(dir)), WithYankedCheck(true))
	if err != nil {
		t.Fatal(err)
	}

	if list.Modules[0].MetadataError != "" || !strings.HasPrefix(list.Modules[1].MetadataError, "parse local metadata ") {
		t.Errorf("MetadataError = %q, %q; want none for absent, a parse error for malformed",
			list.Modules[0].MetadataError, list.Modules[1].MetadataError)
	}
	if len(list.Warnings) != 1 || !strings.HasPrefix(list.Warnings[0], "Could not read metadata file for module malformed from registry file://") {
		t.Errorf("Warnings = %q, want one for malformed", list.Warnings)
	}
}
