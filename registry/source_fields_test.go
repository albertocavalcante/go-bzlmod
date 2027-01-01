package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The Bazel Central Registry writes patch_strip as a string in some
// source.json files (cairo 1.18.4.bcr.2) and uses archive_type in others
// (cxxtest 3.10.1). Bazel accepts both.
func TestSourceFieldsFromTheCentralRegistry(t *testing.T) {
	const body = `{"url":"https://example.com/a.tgz","integrity":"sha256-x",
"patch_strip":"1","archive_type":"tgz"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	for name, opts := range map[string][]ClientOption{
		"validating":     nil,
		"not validating": {WithValidation(false)},
	} {
		t.Run(name, func(t *testing.T) {
			source, err := NewClient(server.URL, opts...).GetSource(context.Background(), "a", "1.0")
			if err != nil {
				t.Fatal(err)
			}
			if source.PatchStrip != 1 || source.ArchiveType != "tgz" {
				t.Errorf("PatchStrip = %d, ArchiveType = %q, want 1, tgz", source.PatchStrip, source.ArchiveType)
			}
		})
	}
}

func TestSourcePatchStripForms(t *testing.T) {
	for input, want := range map[string]int{
		`{"patch_strip":2}`:    2,
		`{"patch_strip":"2"}`:  2,
		`{"patch_strip":null}`: 0,
		`{}`:                   0,
	} {
		var source Source
		if err := json.Unmarshal([]byte(input), &source); err != nil {
			t.Errorf("%s: %v", input, err)
		} else if source.PatchStrip != want {
			t.Errorf("%s: PatchStrip = %d, want %d", input, source.PatchStrip, want)
		}
	}
	for _, input := range []string{
		`{"patch_strip":"one"}`, `{"patch_strip":""}`, `{"patch_strip":1.5}`,
		`{"patch_strip":true}`, `{"patch_strip":[1]}`, `{"patch_strip":"null"}`,
	} {
		var source Source
		if err := json.Unmarshal([]byte(input), &source); err == nil {
			t.Errorf("%s: accepted", input)
		}
	}
}

func TestSourceValidationStaysStrict(t *testing.T) {
	for _, input := range []string{
		`{"url":"https://example.com/a.tgz","integrity":"sha256-x","no_such_field":1}`,
		`{"url":"https://example.com/a.tgz","integrity":"sha256-x","patch_strip":"-1"}`,
		`{"url":"https://example.com/a.tgz","integrity":"sha256-x"} {}`,
	} {
		if _, err := ValidateSourceJSON([]byte(input)); err == nil {
			t.Errorf("ValidateSourceJSON(%s): accepted", input)
		}
		if err := NewValidator().ValidateSource([]byte(input)); err == nil {
			t.Errorf("ValidateSource(%s): accepted", input)
		}
	}
}
