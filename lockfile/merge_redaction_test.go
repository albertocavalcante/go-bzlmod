package lockfile

import "testing"

func TestMergeConflictHidesCredentials(t *testing.T) {
	a, b := "sha256-a", "sha256-b"
	const url = "https://user:secret@registry.test/modules/m/1.0/MODULE.bazel?token=abc"
	l := &Lockfile{RegistryFileHashes: map[string]*string{url: &a}}
	other := &Lockfile{RegistryFileHashes: map[string]*string{url: &b}}

	err := l.Merge(other, MergeOptions{Strategy: MergeErrorOnConflict})

	if err == nil || err.Error() != "failed to merge registry hashes: hash conflict for https://registry.test/modules/m/1.0/MODULE.bazel: existing=sha256-a, new=sha256-b" {
		t.Fatalf("got %v", err)
	}
}
