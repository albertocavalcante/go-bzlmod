package gobzlmod

import (
	"cmp"
	"slices"

	"github.com/albertocavalcante/go-bzlmod/selection/version"
)

// ModuleChange represents an added or removed module in a resolution diff.
type ModuleChange struct {
	// Name is the module name.
	Name string `json:"name"`

	// Version is the module version.
	Version string `json:"version"`
}

// ModuleUpgrade represents a version change for an existing module.
type ModuleUpgrade struct {
	// Name is the module name.
	Name string `json:"name"`

	// OldVersion is the version in the old resolution.
	OldVersion string `json:"old_version"`

	// NewVersion is the version in the new resolution.
	NewVersion string `json:"new_version"`
}

// ResolutionDiff describes the differences between two dependency resolutions.
//
// This is useful for:
//   - Reviewing dependency updates before applying them
//   - Generating changelogs for dependency bumps
//   - Auditing what changed between two MODULE.bazel versions
//   - CI/CD checks to validate dependency changes
//
// Example usage:
//
//	oldResult, _ := Resolve(ctx, oldContent, opts)
//	newResult, _ := Resolve(ctx, newContent, opts)
//	diff := DiffResolutions(oldResult, newResult)
//
//	if !diff.IsEmpty() {
//	    fmt.Printf("Changes: %d added, %d removed, %d upgraded, %d downgraded\n",
//	        len(diff.Added), len(diff.Removed), len(diff.Upgraded), len(diff.Downgraded))
//	}
type ResolutionDiff struct {
	// Added contains modules present in new but not in old.
	Added []ModuleChange `json:"added,omitempty"`

	// Removed contains modules present in old but not in new.
	Removed []ModuleChange `json:"removed,omitempty"`

	// Upgraded contains modules where the new version is higher.
	Upgraded []ModuleUpgrade `json:"upgraded,omitempty"`

	// Downgraded contains modules where the new version is lower.
	Downgraded []ModuleUpgrade `json:"downgraded,omitempty"`
}

// IsEmpty returns true if there are no differences between the resolutions.
func (d *ResolutionDiff) IsEmpty() bool {
	return len(d.Added) == 0 &&
		len(d.Removed) == 0 &&
		len(d.Upgraded) == 0 &&
		len(d.Downgraded) == 0
}

// TotalChanges returns the total number of changes (added + removed + upgraded + downgraded).
func (d *ResolutionDiff) TotalChanges() int {
	return len(d.Added) + len(d.Removed) + len(d.Upgraded) + len(d.Downgraded)
}

// DiffResolutions computes the difference between two resolution results.
//
// The comparison uses Bazel's version comparison semantics, correctly handling
// complex version strings like "1.2.3.bcr.1" and pre-release versions.
//
// Parameters:
//   - oldList: the baseline resolution (nil is treated as empty)
//   - newList: the updated resolution (nil is treated as empty)
//
// Returns a ResolutionDiff describing:
//   - Added: modules in newList but not in oldList
//   - Removed: modules in oldList but not in newList
//   - Upgraded: modules where new version > old version
//   - Downgraded: modules where new version < old version
//
// Multiple selected versions of a module are tracked independently. Unchanged
// coordinates are matched first, then remaining old and new versions are paired
// in ascending version order. Unpaired coordinates are additions or removals.
// Results are sorted by module name and then by version.
func DiffResolutions(oldList, newList *ResolutionList) *ResolutionDiff {
	diff := &ResolutionDiff{}

	oldModules := versionsByModule(oldList)
	newModules := versionsByModule(newList)

	for name, newVersions := range newModules {
		oldOnly, newOnly := unmatchedVersions(oldModules[name], newVersions)
		// Match unchanged coordinates first, then pair remaining versions
		// in ascending order.
		paired := min(len(oldOnly), len(newOnly))
		for i := range paired {
			change := ModuleUpgrade{Name: name, OldVersion: oldOnly[i], NewVersion: newOnly[i]}
			if version.CompareForSort(change.NewVersion, change.OldVersion) > 0 {
				diff.Upgraded = append(diff.Upgraded, change)
			} else {
				diff.Downgraded = append(diff.Downgraded, change)
			}
		}
		for _, v := range oldOnly[paired:] {
			diff.Removed = append(diff.Removed, ModuleChange{Name: name, Version: v})
		}
		for _, v := range newOnly[paired:] {
			diff.Added = append(diff.Added, ModuleChange{Name: name, Version: v})
		}
	}
	for name, oldVersions := range oldModules {
		if _, exists := newModules[name]; !exists {
			for _, v := range oldVersions {
				diff.Removed = append(diff.Removed, ModuleChange{Name: name, Version: v})
			}
		}
	}

	// Sort results for consistent output
	sortModuleChanges(diff.Added)
	sortModuleChanges(diff.Removed)
	sortModuleUpgrades(diff.Upgraded)
	sortModuleUpgrades(diff.Downgraded)

	return diff
}

// versionsByModule groups all versions, including multiple-version overrides.
func versionsByModule(list *ResolutionList) map[string][]string {
	modules := make(map[string][]string)
	if list == nil {
		return modules
	}
	for _, m := range list.Modules {
		modules[m.Name] = append(modules[m.Name], m.Version)
	}
	for name, versions := range modules {
		slices.SortFunc(versions, func(a, b string) int {
			if c := version.CompareForSort(a, b); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		modules[name] = slices.CompactFunc(versions, func(a, b string) bool {
			return version.CompareForSort(a, b) == 0
		})
	}
	return modules
}

// unmatchedVersions removes equal coordinates from two sorted version sets.
func unmatchedVersions(old, newVersions []string) (oldOnly, newOnly []string) {
	i, j := 0, 0
	for i < len(old) && j < len(newVersions) {
		switch c := version.CompareForSort(old[i], newVersions[j]); {
		case c < 0:
			oldOnly = append(oldOnly, old[i])
			i++
		case c > 0:
			newOnly = append(newOnly, newVersions[j])
			j++
		default:
			i++
			j++
		}
	}
	return append(oldOnly, old[i:]...), append(newOnly, newVersions[j:]...)
}

// sortModuleChanges sorts a slice of ModuleChange by name and version.
func sortModuleChanges(changes []ModuleChange) {
	slices.SortFunc(changes, func(a, b ModuleChange) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return version.CompareForSort(a.Version, b.Version)
	})
}

// sortModuleUpgrades sorts a slice of ModuleUpgrade by name and old version.
func sortModuleUpgrades(upgrades []ModuleUpgrade) {
	slices.SortFunc(upgrades, func(a, b ModuleUpgrade) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return version.CompareForSort(a.OldVersion, b.OldVersion)
	})
}
