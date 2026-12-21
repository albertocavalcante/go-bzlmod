package gobzlmod

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/albertocavalcante/go-bzlmod/internal/urltext"
	registrytypes "github.com/albertocavalcante/go-bzlmod/registry"
	"github.com/albertocavalcante/go-bzlmod/selection/version"
)

// checkModuleMetadata fetches metadata for all modules and marks yanked/deprecated status.
// Follows Bazel's fail-open pattern: if metadata.json fetch fails, resolution continues.
//
// This function concurrently fetches metadata for all modules in the resolution list and
// updates their Yanked, YankReason, IsDeprecated, and DeprecationReason fields based on
// the metadata retrieved from the registry.
//
// Parameters:
//   - ctx: Context for cancellation and timeout control
//   - registry: The registry interface to fetch metadata from
//   - opts: Resolution options containing AllowYankedVersions configuration
//   - list: The resolution list to update with metadata information
//
// The function respects the AllowYankedVersions option: a yanked version
// that "all" or its "module@version" allows keeps Yanked and YankReason and
// is also marked YankAllowed, so YankedBehavior and Summary.YankedModules
// leave it out.
//
// Error handling follows Bazel's fail-open pattern (YankedVersionsFunction
// and IndexRegistry.getYankedVersions, Bazel 9.3.3): a registry without the
// module's metadata.json, or with a blank one, yanks nothing, and one whose
// metadata.json cannot be read or parsed leaves the module unchecked, with
// its MetadataError set and Bazel's "Could not read metadata file" warning
// added to list.Warnings. Resolution continues either way. A malformed yanked
// version key or two keys with the same canonical coordinate make the yank
// information unreadable, as Bazel parses keys into Version objects.
func checkModuleMetadata(ctx context.Context, registry Registry, opts ResolutionOptions, list *ResolutionList) {
	// Build allowed yanked versions set for quick lookup
	allowedYanked := buildAllowedYankedSet(opts.AllowYankedVersions)

	type result struct {
		idx               int
		yanked            bool
		yankReason        string
		deprecated        bool
		deprecationReason string
		metadataError     string
	}

	results := make(chan result, len(list.Modules))
	var wg sync.WaitGroup

	for i := range list.Modules {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()

			module := &list.Modules[idx]
			if module.Unused || module.Version == "" {
				return
			}
			origin := metadataRegistryForModule(registry, *module, opts)
			metadata, err := moduleMetadataForVersion(ctx, origin, module.Name, module.Version)
			if errors.Is(err, ErrModuleNotFound) {
				return
			}
			if err == nil && opts.CheckYanked {
				err = validateYankedMetadata(metadata)
			}
			if err != nil {
				// A transport's own message can hold the request URL, credentials
				// included, where RedactError does not reach.
				cause := urltext.RedactError(err).Error()
				if registryURL := cmp.Or(module.Registry, registry.BaseURL()); registryURL != "" {
					cause = strings.ReplaceAll(cause, registryURL, urltext.Display(registryURL))
				}
				results <- result{idx: idx, metadataError: cause}
				return
			}

			res := result{idx: idx}

			// Check yanked status
			if opts.CheckYanked && metadata.IsYanked(module.Version) {
				res.yanked = true
				res.yankReason = metadata.YankReason(module.Version)
			}

			// Check deprecated status
			if metadata.IsDeprecated() {
				res.deprecated = true
				res.deprecationReason = metadata.Deprecated
			}

			if res.yanked || res.deprecated {
				results <- res
			}
		}(i)
	}

	go func() {
		wg.Wait()
		close(results)
	}()

	for res := range results {
		if res.yanked {
			// An allowed version stays marked, as Bazel records it among the
			// selected yanked versions (BazelModuleResolutionFunction.
			// checkNoYankedVersions, Bazel 9.3.3).
			moduleKey := list.Modules[res.idx].Name + "@" + list.Modules[res.idx].Version
			list.Modules[res.idx].Yanked = true
			list.Modules[res.idx].YankReason = res.yankReason
			list.Modules[res.idx].YankAllowed = allowedYanked["all"] || allowedYanked[moduleKey]
		}
		if res.deprecated {
			list.Modules[res.idx].IsDeprecated = true
			list.Modules[res.idx].DeprecationReason = res.deprecationReason
		}
		list.Modules[res.idx].MetadataError = res.metadataError
	}

	// Warn once per module name and registry, as Bazel keys the yanked
	// versions it reads, in the order of list.Modules.
	warned := make(map[string]bool)
	for i := range list.Modules {
		module := &list.Modules[i]
		if module.MetadataError == "" {
			continue
		}
		warning := fmt.Sprintf("Could not read metadata file for module %s from registry %s: %s",
			module.Name, urltext.Display(cmp.Or(module.Registry, registry.BaseURL())), module.MetadataError)
		if !warned[warning] {
			warned[warning] = true
			list.Warnings = append(list.Warnings, warning)
		}
	}
}

// validateYankedMetadata mirrors IndexRegistry.getYankedVersions' Version
// parsing. Reject malformed or duplicate normalized coordinates on the
// resolution path without changing standalone registry metadata helpers.
func validateYankedMetadata(metadata *registrytypes.Metadata) error {
	seen := make(map[string]bool, len(metadata.YankedVersions))
	for _, key := range slices.Sorted(maps.Keys(metadata.YankedVersions)) {
		parsed, err := version.Parse(key)
		if err != nil {
			return fmt.Errorf("invalid yanked version %q: %w", key, err)
		}
		if seen[parsed.Normalized] {
			return fmt.Errorf("duplicate normalized yanked version %q", parsed.Normalized)
		}
		seen[parsed.Normalized] = true
	}
	return nil
}

// blankMetadataError reports a metadata.json holding only whitespace, which
// Bazel reads as absent (IndexRegistry.grabJson, Bazel 9.3.3), so it matches
// ErrModuleNotFound.
func blankMetadataError(moduleName string) error {
	return fmt.Errorf("metadata.json of module %s is blank: %w", moduleName, ErrModuleNotFound)
}

// metadataRegistryForModule preserves explicit registry overrides as well as
// the default chain's selected coordinate origin.
func metadataRegistryForModule(base Registry, module ModuleToResolve, opts ResolutionOptions) Registry {
	if module.Registry == "" {
		return base
	}
	if provider, ok := base.(interface{ GetRegistryForVersion(string, string) string }); ok {
		if provider.GetRegistryForVersion(module.Name, module.Version) == module.Registry {
			return base
		}
	}
	if base.BaseURL() == module.Registry {
		return base
	}
	return registryWithAllOptionsAndTrace(opts.HTTPClient, opts.Cache, opts.Timeout, opts.Logger, sharedRegistryFileTrace(base), module.Registry)
}

// buildAllowedYankedSet creates a set from AllowYankedVersions for O(1) lookup.
// Returns nil if the input list is empty to avoid unnecessary allocations.
func buildAllowedYankedSet(allowed []string) map[string]bool {
	if len(allowed) == 0 {
		return nil
	}
	set := make(map[string]bool, len(allowed))
	for _, v := range allowed {
		set[v] = true
	}
	return set
}
