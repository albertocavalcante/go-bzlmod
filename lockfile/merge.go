package lockfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/albertocavalcante/go-bzlmod/internal/urltext"
)

// MergeStrategy defines how to handle conflicts when merging lockfiles.
type MergeStrategy int

const (
	// MergePreferExisting keeps existing values on conflict.
	MergePreferExisting MergeStrategy = iota

	// MergePreferNew overwrites with new values on conflict.
	MergePreferNew

	// MergeErrorOnConflict returns an error if values differ.
	MergeErrorOnConflict
)

// MergeOptions configures lockfile merge behavior.
type MergeOptions struct {
	// Strategy determines how conflicts are resolved.
	Strategy MergeStrategy

	// VerifyHashes checks that overlapping hashes match.
	VerifyHashes bool
}

// DefaultMergeOptions returns sensible defaults for merging.
func DefaultMergeOptions() MergeOptions {
	return MergeOptions{
		Strategy:     MergePreferNew,
		VerifyHashes: true,
	}
}

// Merge combines another lockfile into this one. On conflict, the receiver
// is unchanged. Registry hashes must match when VerifyHashes is enabled,
// regardless of the conflict strategy. Extensions are merged by ID and scope.
func (l *Lockfile) Merge(other *Lockfile, opts MergeOptions) error {
	if other == nil {
		return nil
	}
	if err := l.validateMerge(other, opts); err != nil {
		return err
	}

	if l.RegistryFileHashes == nil {
		l.RegistryFileHashes = make(map[string]*string)
	}
	for url, hash := range other.RegistryFileHashes {
		if _, exists := l.RegistryFileHashes[url]; !exists || opts.Strategy == MergePreferNew {
			l.RegistryFileHashes[url] = cloneStringPointer(hash)
		}
	}
	if l.SelectedYankedVersions == nil {
		l.SelectedYankedVersions = make(map[string]string)
	}
	for key, reason := range other.SelectedYankedVersions {
		if _, exists := l.SelectedYankedVersions[key]; !exists || opts.Strategy == MergePreferNew {
			l.SelectedYankedVersions[key] = reason
		}
	}
	if l.ModuleExtensions == nil {
		l.ModuleExtensions = make(map[string]ModuleExtensionEntry)
	}
	for extID, entry := range other.ModuleExtensions {
		existing := l.ModuleExtensions[extID]
		if existing == nil {
			l.ModuleExtensions[extID] = maps.Clone(entry)
			continue
		}
		for scope, data := range entry {
			if _, exists := existing[scope]; !exists || opts.Strategy == MergePreferNew {
				existing[scope] = data
			}
		}
	}
	if l.Facts == nil {
		l.Facts = make(map[string]json.RawMessage)
	}
	for factID, fact := range other.Facts {
		if _, exists := l.Facts[factID]; !exists || opts.Strategy == MergePreferNew {
			l.Facts[factID] = slices.Clone(fact)
			// The version describes these facts, so it moves with them.
			l.setFactsVersion(factID, other.FactsVersions)
		}
	}
	return nil
}

// sameExtensionData compares two evaluation states. The metadata is raw JSON,
// so its layout, which says nothing, is left out of the comparison.
func sameExtensionData(a, b ModuleExtensionData) bool {
	a.ModuleExtensionMetadata = compactJSON(a.ModuleExtensionMetadata)
	b.ModuleExtensionMetadata = compactJSON(b.ModuleExtensionMetadata)
	return reflect.DeepEqual(a, b)
}

// compactJSON removes insignificant space. Invalid or absent input is
// returned as it is.
func compactJSON(raw json.RawMessage) json.RawMessage {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return raw
	}
	return buf.Bytes()
}

func (l *Lockfile) setFactsVersion(factID string, source map[string]int) {
	version, ok := source[factID]
	if !ok {
		delete(l.FactsVersions, factID)
		return
	}
	if l.FactsVersions == nil {
		l.FactsVersions = make(map[string]int)
	}
	l.FactsVersions[factID] = version
}

// validateMerge checks all possible conflicts before modifying any map.
func (l *Lockfile) validateMerge(other *Lockfile, opts MergeOptions) error {
	if opts.Strategy < MergePreferExisting || opts.Strategy > MergeErrorOnConflict {
		return fmt.Errorf("invalid merge strategy %d", opts.Strategy)
	}
	if opts.VerifyHashes || opts.Strategy == MergeErrorOnConflict {
		for url, hash := range other.RegistryFileHashes {
			if existing, exists := l.RegistryFileHashes[url]; exists && !registryHashEqual(existing, hash) {
				return fmt.Errorf("failed to merge registry hashes: hash conflict for %s: existing=%s, new=%s", urltext.Display(url), registryHashString(existing), registryHashString(hash))
			}
		}
	}
	if opts.Strategy != MergeErrorOnConflict {
		return nil
	}
	for key, reason := range other.SelectedYankedVersions {
		if existing, exists := l.SelectedYankedVersions[key]; exists && existing != reason {
			return fmt.Errorf("failed to merge yanked versions: yanked version conflict for %s: existing=%s, new=%s", key, existing, reason)
		}
	}
	for extID, entry := range other.ModuleExtensions {
		for scope, data := range entry {
			if existing, exists := l.ModuleExtensions[extID][scope]; exists && !sameExtensionData(existing, data) {
				return fmt.Errorf("module extension conflict for %s scope %s", extID, scope)
			}
		}
	}
	for factID, fact := range other.Facts {
		existing, exists := l.Facts[factID]
		if exists && (!bytes.Equal(existing, fact) || l.FactsVersions[factID] != other.FactsVersions[factID]) {
			return fmt.Errorf("fact conflict for %s", factID)
		}
	}
	return nil
}

// Diff returns the differences between two lockfiles.
func (l *Lockfile) Diff(other *Lockfile) *LockfileDiff {
	diff := &LockfileDiff{
		AddedHashes:   make(map[string]*string),
		RemovedHashes: make(map[string]*string),
		ChangedHashes: make(map[string][2]*string),
	}

	// Compare registry hashes
	for url, hash := range other.RegistryFileHashes {
		existing, exists := l.RegistryFileHashes[url]
		if !exists {
			diff.AddedHashes[url] = cloneStringPointer(hash)
		} else if !registryHashEqual(existing, hash) {
			diff.ChangedHashes[url] = [2]*string{cloneStringPointer(existing), cloneStringPointer(hash)}
		}
	}
	for url, hash := range l.RegistryFileHashes {
		if _, exists := other.RegistryFileHashes[url]; !exists {
			diff.RemovedHashes[url] = cloneStringPointer(hash)
		}
	}

	// Compare version
	if l.Version != other.Version {
		diff.VersionChanged = true
		diff.OldVersion = l.Version
		diff.NewVersion = other.Version
	}

	return diff
}

// LockfileDiff describes differences between two lockfiles.
type LockfileDiff struct {
	VersionChanged bool
	OldVersion     int
	NewVersion     int

	AddedHashes   map[string]*string
	RemovedHashes map[string]*string
	ChangedHashes map[string][2]*string // [old, new]
}

// IsEmpty returns true if there are no differences.
func (d *LockfileDiff) IsEmpty() bool {
	return !d.VersionChanged &&
		len(d.AddedHashes) == 0 &&
		len(d.RemovedHashes) == 0 &&
		len(d.ChangedHashes) == 0
}

// Summary returns a human-readable summary of the differences.
func (d *LockfileDiff) Summary() string {
	if d.IsEmpty() {
		return "no changes"
	}

	var result string
	if d.VersionChanged {
		result += fmt.Sprintf("version: %d -> %d\n", d.OldVersion, d.NewVersion)
	}
	if len(d.AddedHashes) > 0 {
		result += fmt.Sprintf("added: %d registry hashes\n", len(d.AddedHashes))
	}
	if len(d.RemovedHashes) > 0 {
		result += fmt.Sprintf("removed: %d registry hashes\n", len(d.RemovedHashes))
	}
	if len(d.ChangedHashes) > 0 {
		result += fmt.Sprintf("changed: %d registry hashes\n", len(d.ChangedHashes))
	}
	return result
}

// HashContent computes a SHA256 hash of content for use in lockfiles.
func HashContent(content []byte) string {
	hash := sha256.Sum256(content)
	return hex.EncodeToString(hash[:])
}

func registryHashEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func registryHashString(hash *string) string {
	if hash == nil {
		return "<missing>"
	}
	return *hash
}

// VerifyHash checks if content matches the expected hash.
func VerifyHash(content []byte, expectedHash string) bool {
	return HashContent(content) == expectedHash
}
