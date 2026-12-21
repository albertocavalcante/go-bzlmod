package gobzlmod

import (
	"maps"
	"strings"

	lockpkg "github.com/albertocavalcante/go-bzlmod/lockfile"
)

// ToLockfile converts a resolution result into a lockfile-compatible snapshot.
// It preserves Bazel-style registryFileHashes entries, including explicit nil
// "not found" markers, and records the selected yanked versions that were
// allowed, as Bazel's lockfile does (BazelModuleResolutionFunction.
// checkNoYankedVersions, Bazel 9.3.3). Files read from a file:// registry are
// left out, as Bazel leaves them out of its lockfile (BazelLockFileModule,
// Bazel 9.3.3): local registries are under the user's control, and their
// absolute paths would not be portable.
//
// To populate registryFileHashes and Source metadata before calling this
// method, resolve with WithRegistryTrace().
func (r *ResolutionList) ToLockfile() *lockpkg.Lockfile {
	lf := lockpkg.FromRegistryFileHashes(nil)
	if r == nil {
		return lf
	}

	remote := maps.Clone(r.RegistryFileHashes)
	maps.DeleteFunc(remote, func(url string, _ *string) bool { return strings.HasPrefix(url, "file:") })
	lf = lockpkg.FromRegistryFileHashes(remote)
	for _, modules := range [][]ModuleToResolve{r.Modules, r.hiddenAllowedYanked} {
		for _, module := range modules {
			if !module.Yanked || !module.YankAllowed {
				continue
			}
			lf.AllowYankedVersion(lockpkg.ModuleKey{Name: module.Name, Version: module.Version}, module.YankReason)
		}
	}

	return lf
}
