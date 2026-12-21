package lockfile

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestMergeVerifiesOverlappingHashes(t *testing.T) {
	for _, strategy := range []MergeStrategy{MergePreferExisting, MergePreferNew} {
		old, incoming := New(), New()
		old.SetRegistryHash("overlap", "old")
		incoming.SetRegistryHash("overlap", "new")
		incoming.SetRegistryHash("added", "hash")
		if err := old.Merge(incoming, MergeOptions{Strategy: strategy, VerifyHashes: true}); err == nil {
			t.Fatal("expected hash verification failure")
		}
		if old.GetRegistryHash("overlap") != "old" || old.HasRegistryHash("added") {
			t.Fatal("verification failure modified receiver")
		}
	}
}

func TestMergeConflictIsAtomic(t *testing.T) {
	for _, conflict := range []string{"yanked", "extension", "fact"} {
		t.Run(conflict, func(t *testing.T) {
			old, incoming := New(), New()
			incoming.SetRegistryHash("added", "hash")
			switch conflict {
			case "yanked":
				key := ModuleKey{Name: "foo", Version: "1.0"}
				old.AllowYankedVersion(key, "old")
				incoming.AllowYankedVersion(key, "new")
			case "extension":
				old.ModuleExtensions["ext"] = ModuleExtensionEntry{"general": {UsagesDigest: "old"}}
				incoming.ModuleExtensions["ext"] = ModuleExtensionEntry{"general": {UsagesDigest: "new"}}
			case "fact":
				old.Facts["fact"] = json.RawMessage(`"old"`)
				incoming.Facts["fact"] = json.RawMessage(`"new"`)
			}
			before, err := old.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if err := old.Merge(incoming, MergeOptions{Strategy: MergeErrorOnConflict}); err == nil {
				t.Fatal("expected merge conflict")
			}
			after, err := old.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("merge failure changed lockfile: before %s, after %s", before, after)
			}
		})
	}
}

func TestMergeIntoZeroValueAndIndependentEntries(t *testing.T) {
	var old Lockfile
	incoming := New()
	incoming.SetRegistryHash("url", "hash")
	incoming.AllowYankedVersion(ModuleKey{Name: "foo", Version: "1.0"}, "reason")
	incoming.ModuleExtensions["ext"] = ModuleExtensionEntry{"general": {UsagesDigest: "one"}}
	incoming.Facts["fact"] = json.RawMessage(`"one"`)
	if err := old.Merge(incoming, DefaultMergeOptions()); err != nil {
		t.Fatal(err)
	}
	if old.GetRegistryHash("url") != "hash" || len(old.SelectedYankedVersions) != 1 || len(old.ModuleExtensions) != 1 || len(old.Facts) != 1 {
		t.Fatal("merge did not initialize all receiver maps")
	}
	another := New()
	another.ModuleExtensions["ext"] = ModuleExtensionEntry{"linux_amd64": {UsagesDigest: "two"}}
	if err := old.Merge(another, DefaultMergeOptions()); err != nil {
		t.Fatal(err)
	}
	if len(incoming.ModuleExtensions["ext"]) != 1 {
		t.Fatal("merging into the receiver mutated the source extension entry")
	}
	old.Facts["fact"][1] = 'x'
	if string(incoming.Facts["fact"]) != `"one"` {
		t.Fatal("fact bytes alias the source")
	}
}
