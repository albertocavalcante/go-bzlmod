package lockfile

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Bazel refuses a lockfile that lacks a property it wrote, or whose null has
// become an empty string. Reading and writing must therefore keep every key and
// value of a file Bazel wrote.
func TestRoundTripKeepsEveryValueBazelWrote(t *testing.T) {
	fixtures, err := filepath.Glob(filepath.Join("testdata", "*.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("no lockfile fixtures found")
	}
	for _, path := range fixtures {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			assertRoundTripKeeps(t, data)
		})
	}
}

// The round trip only means something if the fixtures hold the values that
// used to be lost. A regenerated fixture must keep them.
func TestRecordedInputFixturesHoldTheLossyCases(t *testing.T) {
	for file, cases := range map[string][]string{
		"v18_recorded_inputs.lock": {
			`"GOBZLMOD_UNSET": null`, `"GOBZLMOD_EMPTY": ""`, `"attributes": {}`,
			`"recordedRepoMappingEntries": []`, `"moduleExtensionMetadata"`,
		},
		"v26_recorded_inputs.lock": {
			`"recordedInputs"`, `ENV:GOBZLMOD_UNSET \\0`, `"ENV:GOBZLMOD_EMPTY "`, `"attributes": {}`,
			`"moduleExtensionMetadata"`,
		},
	} {
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range cases {
			if !bytes.Contains(data, []byte(want)) {
				t.Errorf("%s no longer holds %s", file, want)
			}
		}
	}
}

func TestMergeIgnoresMetadataLayout(t *testing.T) {
	withMetadata := func(metadata string) *Lockfile {
		lf := New()
		lf.ModuleExtensions["ext"] = ModuleExtensionEntry{"general": {
			ModuleExtensionMetadata: json.RawMessage(metadata),
		}}
		return lf
	}
	strict := MergeOptions{Strategy: MergeErrorOnConflict}

	merged := withMetadata(`{"reproducible":false}`)
	if err := merged.Merge(withMetadata("{\r\n  \"reproducible\": false\r\n}"), strict); err != nil {
		t.Errorf("layout alone conflicted: %v", err)
	}
	if err := merged.Merge(withMetadata(`{"reproducible":true}`), strict); err == nil {
		t.Error("different metadata did not conflict")
	}
}

func TestRoundTripKeepsFactsVersions(t *testing.T) {
	// Shape written by Bazel 9.4.0 (BazelLockFileValue.getFactsVersions).
	assertRoundTripKeeps(t, []byte(`{"lockFileVersion":28,"registryFileHashes":{},
"selectedYankedVersions":{},"moduleExtensions":{},
"facts":{"//:e.bzl%e":{"a":"b"}},"factsVersions":{"//:e.bzl%e":2}}`))
}

func TestMergeKeepsFactsWithTheirVersion(t *testing.T) {
	facts := func(value string, version map[string]int) *Lockfile {
		lf := New()
		lf.Facts["ext"] = json.RawMessage(value)
		lf.FactsVersions = version
		return lf
	}

	versioned := facts(`"new"`, map[string]int{"ext": 2})
	merged := facts(`"old"`, nil)
	if err := merged.Merge(versioned, DefaultMergeOptions()); err != nil {
		t.Fatal(err)
	}
	if merged.FactsVersions["ext"] != 2 {
		t.Errorf("FactsVersions = %v, want the incoming version", merged.FactsVersions)
	}

	// Facts without a version are version 0; the old one must not stay.
	if err := merged.Merge(facts(`"plain"`, nil), DefaultMergeOptions()); err != nil {
		t.Fatal(err)
	}
	if _, ok := merged.FactsVersions["ext"]; ok {
		t.Errorf("FactsVersions = %v, want none", merged.FactsVersions)
	}

	kept := facts(`"old"`, map[string]int{"ext": 1})
	if err := kept.Merge(versioned, MergeOptions{Strategy: MergePreferExisting}); err != nil {
		t.Fatal(err)
	}
	if kept.FactsVersions["ext"] != 1 {
		t.Errorf("FactsVersions = %v, want the existing version", kept.FactsVersions)
	}

	strict := facts(`"new"`, map[string]int{"ext": 1})
	if err := strict.Merge(versioned, MergeOptions{Strategy: MergeErrorOnConflict}); err == nil {
		t.Error("differing facts versions did not conflict")
	}
}

func assertRoundTripKeeps(t *testing.T, data []byte) {
	t.Helper()
	lf, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	written, err := lf.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	assertJSONContains(t, "$", decodeJSON(t, data), decodeJSON(t, written))
}

func decodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// assertJSONContains requires every key and value of want in got. Keys that
// only got has are allowed: Parse fills in repo rule identifiers, which Bazel
// ignores.
func assertJSONContains(t *testing.T, path string, want, got any) {
	t.Helper()
	wantObject, ok := want.(map[string]any)
	if !ok {
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%s = %v, want %v", path, got, want)
		}
		return
	}
	gotObject, ok := got.(map[string]any)
	if !ok {
		t.Errorf("%s = %v, want an object", path, got)
		return
	}
	for key, value := range wantObject {
		if _, ok := gotObject[key]; !ok {
			t.Errorf("%s lost key %q", path, key)
			continue
		}
		assertJSONContains(t, path+"."+key, value, gotObject[key])
	}
}
