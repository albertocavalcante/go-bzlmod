package gobzlmod

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/albertocavalcante/go-bzlmod/selection"
)

// computeSummary populates aggregate statistics on a ResolutionList.
// Must be called after the Modules slice is fully populated and metadata
// (yanked, deprecated, bazel compat) has been applied.
func computeSummary(list *ResolutionList) {
	list.Summary.TotalModules = len(list.Modules)
	list.Summary.ProductionModules = 0
	list.Summary.DevModules = 0
	list.Summary.YankedModules = 0
	list.Summary.DeprecatedModules = 0
	list.Summary.IncompatibleModules = 0

	for _, m := range list.Modules {
		if m.DevDependency {
			list.Summary.DevModules++
		} else {
			list.Summary.ProductionModules++
		}
		if m.Yanked && !m.YankAllowed {
			list.Summary.YankedModules++
		}
		if m.IsDeprecated {
			list.Summary.DeprecatedModules++
		}
		if m.IsBazelIncompatible {
			list.Summary.IncompatibleModules++
		}
	}
}

// applyYankedBehavior adds warnings or returns an error based on the
// configured YankedBehavior. computeSummary must be called first so that
// YankedModules is populated.
func applyYankedBehavior(list *ResolutionList, opts ResolutionOptions) error {
	if list.Summary.YankedModules == 0 {
		return nil
	}
	switch opts.YankedBehavior {
	case YankedVersionAllow:
		// Yanked info is populated but no warnings or errors.
	case YankedVersionWarn:
		for _, m := range list.Modules {
			if m.Yanked && !m.YankAllowed {
				list.Warnings = append(list.Warnings,
					fmt.Sprintf("module %s@%s is yanked: %s", m.Name, m.Version, m.YankReason))
			}
		}
	case YankedVersionError:
		yankedModules := make([]ModuleToResolve, 0, list.Summary.YankedModules)
		for _, m := range list.Modules {
			if m.Yanked && !m.YankAllowed {
				yankedModules = append(yankedModules, m)
			}
		}
		return &YankedVersionsError{Modules: yankedModules}
	}
	return nil
}

// applyDeprecatedWarnings appends deprecation warnings when WarnDeprecated is
// enabled and deprecated modules are present. computeSummary must be called first.
func applyDeprecatedWarnings(list *ResolutionList, opts ResolutionOptions) {
	if !opts.WarnDeprecated || list.Summary.DeprecatedModules == 0 {
		return
	}
	for _, m := range list.Modules {
		if m.IsDeprecated {
			list.Warnings = append(list.Warnings,
				fmt.Sprintf("module %s is deprecated: %s", m.Name, m.DeprecationReason))
		}
	}
}

// applyBazelCompatBehavior adds warnings or returns an error based on the
// configured BazelCompatibilityMode. computeSummary must be called first.
func applyBazelCompatBehavior(list *ResolutionList, opts ResolutionOptions) error {
	if list.Summary.IncompatibleModules == 0 {
		return nil
	}
	switch opts.BazelCompatibilityMode {
	case BazelCompatibilityOff:
		// Incompatibility info is populated but no warnings or errors.
	case BazelCompatibilityWarn:
		for _, m := range list.Modules {
			if m.IsBazelIncompatible {
				list.Warnings = append(list.Warnings,
					fmt.Sprintf("module %s@%s is incompatible with Bazel %s: %s",
						m.Name, m.Version, opts.BazelVersion, m.BazelIncompatibilityReason))
			}
		}
	case BazelCompatibilityError:
		incompatible := make([]ModuleToResolve, 0, list.Summary.IncompatibleModules)
		for _, m := range list.Modules {
			if m.IsBazelIncompatible {
				incompatible = append(incompatible, m)
			}
		}
		return &BazelIncompatibilityError{
			BazelVersion: opts.BazelVersion,
			Modules:      incompatible,
		}
	}
	return nil
}

// applySelectedModuleChecks follows BazelModuleResolutionFunction: version
// policies and repository source reads operate on the selected dependency
// graph, independently of the mod graph inspection flags. Unused coordinates
// can have missing sources or incompatible versions, and hidden builtin
// dependencies still participate in resolution.
func (r *selectionResolver) applySelectedModuleChecks(ctx context.Context, visible *ResolutionList, result *selection.Result, root *ModuleInfo, infos map[string]*ModuleInfo) error {
	opts := r.options
	checkCompatibility := opts.BazelCompatibilityMode != BazelCompatibilityOff && opts.BazelVersion != ""
	if !opts.CheckYanked && !opts.WarnDeprecated && !checkCompatibility && !opts.TraceRegistryFiles {
		computeSummary(visible)
		return nil
	}

	visibleIndex := make(map[selection.ModuleKey]int, len(visible.Modules))
	for i, module := range visible.Modules {
		visibleIndex[selection.ModuleKey{Name: module.Name, Version: module.Version}] = i
	}

	rootKey := selection.ModuleKey{Name: root.Name, Version: root.Version}
	overrides := overrideIndex(root.Overrides)
	checked := &ResolutionList{Modules: make([]ModuleToResolve, 0, len(result.ResolvedGraph))}
	for key := range result.ResolvedGraph {
		if key == rootKey {
			continue
		}
		if i, ok := visibleIndex[key]; ok {
			checked.Modules = append(checked.Modules, visible.Modules[i])
			continue
		}
		registryURL := registryURLForModule(r.registry.BaseURL(), key.Name, overrides)
		if chain, ok := r.registry.(*registryChain); ok && registryURL == r.registry.BaseURL() {
			if origin := chain.GetRegistryForVersion(key.Name, key.Version); origin != "" {
				registryURL = origin
			}
		}
		if r.isBuiltinKey(key) {
			registryURL = ""
		}
		checked.Modules = append(checked.Modules, ModuleToResolve{Name: key.Name, Version: key.Version, Registry: registryURL})
	}
	slices.SortFunc(checked.Modules, func(a, b ModuleToResolve) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Version, b.Version)
	})

	if opts.CheckYanked || opts.WarnDeprecated {
		checkModuleMetadata(ctx, r.registry, opts, checked)
	}
	dependencyCount := len(checked.Modules)
	if checkCompatibility {
		checkModuleBazelCompatibility(checked.Modules, infos, opts.BazelVersion)
		if len(root.BazelCompatibility) > 0 {
			rootModule := ModuleToResolve{Name: root.Name, Version: root.Version}
			markModuleBazelCompatibility(&rootModule, root.BazelCompatibility, opts.BazelVersion)
			checked.Modules = append(checked.Modules, rootModule)
		}
	}
	computeSummary(checked)
	if err := applyBazelCompatBehavior(checked, opts); err != nil {
		return err
	}
	if err := applyYankedBehavior(checked, opts); err != nil {
		return err
	}
	applyDeprecatedWarnings(checked, opts)

	// The root's source is never read here; RegistrySource adds its own
	// registry metadata after dependency resolution.
	checked.Modules = checked.Modules[:dependencyCount]
	if err := enrichResolutionList(ctx, r.registry, opts, root.Overrides, checked); err != nil {
		return err
	}
	visible.Warnings = append(visible.Warnings, checked.Warnings...)
	visible.RegistryFileHashes = checked.RegistryFileHashes
	for _, module := range checked.Modules {
		key := selection.ModuleKey{Name: module.Name, Version: module.Version}
		if i, ok := visibleIndex[key]; ok {
			visible.Modules[i] = module
		} else if module.Yanked && module.YankAllowed {
			visible.hiddenAllowedYanked = append(visible.hiddenAllowedYanked, module)
		}
	}
	computeSummary(visible)
	return nil
}
