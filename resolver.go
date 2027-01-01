package gobzlmod

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/albertocavalcante/go-bzlmod/bazeltools"
	"github.com/albertocavalcante/go-bzlmod/graph"
	"github.com/albertocavalcante/go-bzlmod/internal/compat"
	registrytypes "github.com/albertocavalcante/go-bzlmod/registry"
	"github.com/albertocavalcante/go-bzlmod/selection"
	"github.com/albertocavalcante/go-bzlmod/selection/version"
)

const (
	defaultMaxConcurrency            = 5
	builtinBazelToolsModule          = "bazel_tools"
	builtinLocalConfigPlatformModule = "local_config_platform"

	overrideTypeSingleVersion = "single_version"
	overrideTypeMultiple      = "multiple_version"
	overrideTypeGit           = "git"
	overrideTypeLocalPath     = "local_path"
	overrideTypeArchive       = "archive"
)

func includeVisibleLocalConfigPlatform(bazelVersion string) bool {
	if bazelVersion == "" {
		return false
	}
	return version.Compare(bazelVersion, "9.0.0") < 0
}

func isNotFound(err error) bool {
	var regErr *RegistryError
	return errors.As(err, &regErr) && regErr.StatusCode == http.StatusNotFound
}

// bazelToolsRootDeps returns Bazel's built-in MODULE.tools dependencies as
// implicit root deps. They participate in selection but are hidden from the
// default visible graph.
func bazelToolsRootDeps(
	bazelVersion string,
	lookup BazelToolsLookup,
	transformer BazelToolsTransformer,
) []Dependency {
	useTaggedLookup := lookup == nil
	if useTaggedLookup {
		lookup = bazeltools.LookupDeps
	}
	deps := lookup(bazelVersion)
	if transformer != nil {
		deps = transformer(bazelVersion, slices.Clone(deps))
	}
	if deps == nil {
		return nil
	}
	rootDeps := make([]Dependency, 0, len(deps))
	for _, toolDep := range deps {
		rootDeps = append(rootDeps, Dependency{
			Name:       toolDep.Name,
			Version:    toolDep.Version,
			IsNodepDep: useTaggedLookup && bazeltools.IsNodepDependency(bazelVersion, toolDep.Name),
		})
	}
	return rootDeps
}

// ignoresCompatibilityLevels follows ModuleFileGlobals in the release branches:
// 8.6 removed enforcement; 9.0 branched earlier and 9.1 removed it again.
func ignoresCompatibilityLevels(bazelVersion string) bool {
	return bazelVersion != "" && ((version.Compare(bazelVersion, "8.6.0") >= 0 && version.Compare(bazelVersion, "9.0.0") < 0) || version.Compare(bazelVersion, "9.1.0") >= 0)
}

// checkFieldCompatibility checks if bzlmod fields used in the root module are
// compatible with the target Bazel version.
func checkFieldCompatibility(rootModule *ModuleInfo, bazelVersion string) []string {
	if bazelVersion == "" {
		return nil
	}
	var warnings []string
	for _, dep := range rootModule.Dependencies {
		if dep.MaxCompatibilityLevelSet || dep.MaxCompatibilityLevel > 0 {
			if w := compat.CheckField(bazelVersion, "max_compatibility_level"); w != nil {
				warnings = append(warnings,
					fmt.Sprintf("bazel_dep(%s): %s", dep.Name, w.String()))
				break
			}
		}
	}
	return warnings
}

// selectionResolver resolves dependencies using Bazel's complete selection algorithm.
// This is the sole resolution engine used by all public API functions.
type selectionResolver struct {
	registry Registry
	options  ResolutionOptions
	// unfetched maps each override that buildDepGraph stubbed (see
	// UnfetchedSourceOverrides) to its override type.
	unfetched map[string]string
	// originalDeps records declarations before discovery overrides or selection
	// transform them. It is only populated for the unused-module view.
	originalDeps map[selection.ModuleKey][]selection.DepSpec
}

// buildRegistry constructs a Registry from ResolutionOptions.
// Uses BCR as default when no registries are configured.
func buildRegistry(opts ResolutionOptions) Registry {
	urls := opts.Registries
	if len(urls) == 0 {
		urls = DefaultRegistries
	}
	return resolutionRegistry(opts, newRegistryTraceIfEnabled(opts.TraceRegistryFiles), urls...)
}

func resolutionRegistry(opts ResolutionOptions, trace *registryFileTrace, urls ...string) Registry {
	reg := registryWithAllOptionsAndTrace(opts.HTTPClient, opts.Cache, opts.Timeout, opts.Logger, trace, urls...)
	configureRegistryEvaluator(reg, registryEvaluationFor(opts))
	return reg
}

// validateRootOverrides rejects the overrides that Bazel rejects while it
// evaluates the root module file. Overrides of other modules are ignored.
//
// Reference: ModuleThreadContext.addOverride,
// ModuleFileGlobals.multipleVersionOverride and ModuleFileFunction, Bazel 9.0.0
// https://github.com/bazelbuild/bazel/blob/9.0.0/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileFunction.java
func validateRootOverrides(root *ModuleInfo) error {
	overridden := make(map[string]bool, len(root.Overrides))
	for _, override := range root.Overrides {
		if override.Type == overrideTypeMultiple && len(override.Versions) < 2 {
			return &BadModuleError{Message: "multiple_version_override() must specify at least 2 versions"}
		}
		if overridden[override.ModuleName] {
			return &BadModuleError{Message: fmt.Sprintf("multiple overrides for dep %s found", override.ModuleName)}
		}
		overridden[override.ModuleName] = true
	}
	if root.Name != "" && overridden[root.Name] {
		return &BadModuleError{Message: fmt.Sprintf("invalid override for the root module found: %s", root.Name)}
	}
	return nil
}

// Resolve performs dependency resolution using Bazel's selection algorithm.
// It returns a ResolutionList with the resolved modules and optionally an
// unpruned view for debugging.
func (r *selectionResolver) Resolve(ctx context.Context, rootModule *ModuleInfo) (*ResolutionList, error) {
	if rootModule == nil {
		return nil, fmt.Errorf("root module is nil")
	}
	// Normalize the selection identity without mutating caller-owned data.
	rootCopy := *rootModule
	rootCopy.Version = registrytypes.NormalizeVersion(rootCopy.Version)
	rootModule = &rootCopy
	if err := validateRootOverrides(rootModule); err != nil {
		return nil, err
	}
	if err := validateOverrideRegistries(rootModule.Overrides); err != nil {
		return nil, err
	}
	if err := r.validateRepositoryNames(rootModule); err != nil {
		return nil, err
	}

	// Phase 1: Build the raw dependency graph by fetching all transitive deps
	depGraph, moduleInfoCache, err := r.buildDepGraph(ctx, rootModule)
	if err != nil {
		return nil, fmt.Errorf("build dependency graph: %w", err)
	}

	// Bazel 8.6 and 9.1 removed compatibility levels (the 9.0 branch retained
	// them). Keep parsed intent intact and normalize only the effective graph.
	if ignoresCompatibilityLevels(r.options.BazelVersion) {
		for _, module := range depGraph.Modules {
			module.CompatLevel = 0
			for i := range module.Deps {
				module.Deps[i].MaxCompatibilityLevel = -1
			}
			for i := range module.NodepDeps {
				module.NodepDeps[i].MaxCompatibilityLevel = -1
			}
		}
	}

	// Phase 2: Convert overrides to selection package format.
	// Bazel 7+ rejects overrides whose names never appeared during discovery.
	// Bazel 6.6.0 does not perform this check.
	overrides := convertOverrides(rootModule.Overrides)
	if r.options.BazelVersion == "" || version.Compare(r.options.BazelVersion, "7.0.0") >= 0 {
		if validationErr := verifyOverrideModules(depGraph, overrides); validationErr != nil {
			return nil, validationErr
		}
	}

	// Phase 3: Run Bazel's selection algorithm
	originalRootDeps := slices.Clone(depGraph.Modules[depGraph.RootKey].Deps)
	result, err := selection.RunBazelContext(ctx, depGraph, overrides)
	if err != nil {
		return nil, fmt.Errorf("selection algorithm: %w", err)
	}

	// Phase 4: Convert result to ResolutionList
	list, err := r.buildResult(ctx, result, rootModule, moduleInfoCache)
	if err != nil {
		return nil, err
	}
	warnings, err := checkDirectDeps(r.options.DirectDepsMode, originalRootDeps, result.ResolvedGraph[depGraph.RootKey].Deps)
	if err != nil {
		return nil, err
	}
	list.Warnings = append(list.Warnings, warnings...)
	return list, nil
}

// validateRepositoryNames mirrors ModuleThreadContext.addRepoNameUsage.
// An ignored dev dependency reserves its explicit repo name even though it
// contributes no dependency edge. A nodep declaration does not reserve a name.
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
func (r *selectionResolver) validateRepositoryNames(module *ModuleInfo) error {
	seen := make(map[string]string)
	reserve := func(name, usage string) error {
		if name == "" {
			return nil
		}
		if previous, ok := seen[name]; ok {
			return &BadModuleError{Message: fmt.Sprintf("repo name %q cannot be defined %s: already defined %s", name, usage, previous)}
		}
		seen[name] = usage
		return nil
	}
	ownName := cmp.Or(module.RepoName, module.Name)
	if err := r.validateRepoNameForVersion(module.RepoName); err != nil {
		return err
	}
	if err := reserve(ownName, "as the module's own repository"); err != nil {
		return err
	}
	for _, builtin := range r.appendBuiltinDeps(nil, module.Name) {
		if err := reserve(builtin.Name, "as a built-in dependency"); err != nil {
			return err
		}
	}
	for _, dep := range module.Dependencies {
		if dep.IsNodepDep {
			continue
		}
		if err := r.validateRepoNameForVersion(dep.RepoName); err != nil {
			return err
		}
		if err := reserve(cmp.Or(dep.RepoName, dep.Name), fmt.Sprintf("by bazel_dep(%q)", dep.Name)); err != nil {
			return err
		}
	}
	return nil
}

// Bazel used alphabetic initial characters for user-provided repository
// names until 8.3; modern versions permit ASCII digits as well.
func (r *selectionResolver) validateRepoNameForVersion(name string) error {
	if err := validateUserRepoName(name); err != nil {
		return err
	}
	if name != "" && r.options.BazelVersion != "" && version.Compare(r.options.BazelVersion, "8.3.0") < 0 &&
		name[0] >= '0' && name[0] <= '9' {
		return &BadModuleError{Message: fmt.Sprintf("invalid user-provided repo name %q: must start with a letter in Bazel %s", name, r.options.BazelVersion)}
	}
	return nil
}

// buildDepSpecs converts Dependency entries to selection.DepSpec, applying
// override-driven version rewrites (single_version pins the override version;
// git/local_path/archive overrides resolve to an empty version since they are
// not looked up in a registry). Non-root modules always ignore dev deps,
// matching Bazel's behavior that only the root module's dev_dependency=True
// bazel_dep entries participate in resolution.
func (r *selectionResolver) buildDepSpecs(deps []Dependency, isRoot bool, overrideMap map[string]Override) []selection.DepSpec {
	specs := make([]selection.DepSpec, 0, len(deps))
	for _, dep := range deps {
		// Match Bazel: non-root modules always ignore dev dependencies.
		if dep.DevDependency && (!isRoot || !r.options.IncludeDevDeps) {
			continue
		}

		depVersion := registrytypes.NormalizeVersion(dep.Version)
		if override, ok := overrideMap[dep.Name]; ok {
			switch override.Type {
			case overrideTypeSingleVersion:
				if override.Version != "" {
					depVersion = registrytypes.NormalizeVersion(override.Version)
				}
			case overrideTypeGit, overrideTypeLocalPath, overrideTypeArchive:
				// Match Bazel: non-registry overrides use empty version.
				depVersion = ""
			}
		}

		maxCL := dep.MaxCompatibilityLevel
		if maxCL == 0 && !dep.MaxCompatibilityLevelSet {
			maxCL = -1
		}
		specs = append(specs, selection.DepSpec{
			Name:                  dep.Name,
			Version:               depVersion,
			MaxCompatibilityLevel: maxCL,
		})
	}
	return specs
}

// parseLocalPathOverrideModule parses the MODULE.bazel for a local_path
// override target, which may point directly at a MODULE.bazel file or at a
// directory containing one.
func parseLocalPathOverrideModule(path string) (*ModuleInfo, error) {
	return parseLocalPathWithEvaluator(context.Background(), path, ResolutionOptions{})
}

func parseLocalPathWithEvaluator(ctx context.Context, path string, opts ResolutionOptions) (*ModuleInfo, error) {
	moduleFile := path
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		moduleFile = filepath.Join(path, "MODULE.bazel")
	}
	return parseEvaluatedFile(ctx, moduleFile, true, true, true, opts.BazelVersion, opts.ModuleEvaluator) // a non-root module skips dev_dependency includes
}

// loadSourceOverride keeps source acquisition at an explicit I/O boundary.
// Bazel fetches every non-registry override and reads its MODULE.bazel
// (ModuleFileFunction.getModuleFile, Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileFunction.java#L747).
// Only local paths are read here. With unfetched, a git or archive override
// stands in as a module without dependencies and stubbed reports it.
func (r *selectionResolver) loadSourceOverride(ctx context.Context, override Override) (info *ModuleInfo, stubbed bool, err error) {
	if override.Type != overrideTypeLocalPath {
		if r.options.UnfetchedSourceOverrides {
			return &ModuleInfo{}, true, nil
		}
		return nil, false, &UnsupportedInputError{Directive: override.Type + "_override"}
	}
	if override.Path == "" {
		return nil, false, fmt.Errorf("local_path_override requires a nonempty path")
	}
	info, err = parseLocalPathWithEvaluator(ctx, override.Path, r.options)
	if err != nil {
		return nil, false, err
	}
	if info.Name != override.ModuleName {
		return nil, false, &BadModuleError{Message: fmt.Sprintf("local override for %q declares module %q", override.ModuleName, info.Name)}
	}
	return info, false, r.validateRepositoryNames(info)
}

// appendBuiltinDeps models ModuleThreadContext.buildModule (Bazel 9.0.0):
// every module has a dependency on each builtin, excluding itself.
// https://github.com/bazelbuild/bazel/blob/9.0.0/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleThreadContext.java
func (r *selectionResolver) appendBuiltinDeps(deps []selection.DepSpec, moduleName string) []selection.DepSpec {
	if r.options.BazelVersion == "" {
		return deps
	}
	if moduleName != builtinBazelToolsModule {
		deps = append(deps, selection.DepSpec{Name: builtinBazelToolsModule, MaxCompatibilityLevel: -1})
	}
	if moduleName != builtinLocalConfigPlatformModule && includeVisibleLocalConfigPlatform(r.options.BazelVersion) {
		deps = append(deps, selection.DepSpec{Name: builtinLocalConfigPlatformModule, MaxCompatibilityLevel: -1})
	}
	return deps
}

// addBuiltinBazelToolsDeps adds Bazel's built-in module(s), separating nodep
// requirements from regular dependencies as declared in MODULE.tools.
func (r *selectionResolver) addBuiltinBazelToolsDeps(
	modules map[selection.ModuleKey]*selection.Module,
	buildDepSpecs func([]Dependency, bool) []selection.DepSpec,
	rootDeps []selection.DepSpec,
	rootName string,
) []selection.DepSpec {
	if r.options.BazelVersion == "" {
		return rootDeps
	}

	tools := bazelToolsRootDeps(
		r.options.BazelVersion,
		r.options.BazelToolsLookup,
		r.options.BazelToolsTransformer,
	)
	var toolDeps, toolNodepDeps []Dependency
	for _, dep := range tools {
		if dep.IsNodepDep {
			toolNodepDeps = append(toolNodepDeps, dep)
		} else {
			toolDeps = append(toolDeps, dep)
		}
	}

	if includeVisibleLocalConfigPlatform(r.options.BazelVersion) {
		localConfigKey := selection.ModuleKey{Name: builtinLocalConfigPlatformModule}
		// LocalConfigPlatformFunction (Bazel 6.6–8.6) generates a
		// MODULE.bazel depending on platforms@0.0.7. Custom tool lookups
		// supply synthetic dependency sets: use their platforms coordinate
		// when present and otherwise avoid injecting unrelated registry IO.
		var platformDeps []Dependency
		for _, tool := range toolDeps {
			if tool.Name == "platforms" {
				platform := tool
				if r.options.BazelToolsLookup == nil && r.options.BazelToolsTransformer == nil {
					platform.Version = "0.0.7"
				}
				platformDeps = append(platformDeps, platform)
				break
			}
		}
		localDeps := r.appendBuiltinDeps(buildDepSpecs(platformDeps, false), builtinLocalConfigPlatformModule)
		modules[localConfigKey] = &selection.Module{Key: localConfigKey, Deps: localDeps}
		if r.originalDeps != nil {
			r.originalDeps[localConfigKey] = r.buildDepSpecs(platformDeps, false, nil)
		}
	}

	bazelToolsKey := selection.ModuleKey{Name: builtinBazelToolsModule}
	if r.originalDeps != nil {
		r.originalDeps[bazelToolsKey] = r.buildDepSpecs(toolDeps, false, nil)
	}
	modules[bazelToolsKey] = &selection.Module{
		Key:       bazelToolsKey,
		Deps:      r.appendBuiltinDeps(buildDepSpecs(toolDeps, false), builtinBazelToolsModule),
		NodepDeps: buildDepSpecs(toolNodepDeps, false),
	}
	return r.appendBuiltinDeps(rootDeps, rootName)
}

// buildDepGraph fetches all transitive dependencies and builds a selection.DepGraph.
// It also returns a moduleInfoCache mapping "name@version" ("name@" for a
// non-registry override) to the parsed *ModuleInfo of every module read, for
// post-resolution compatibility checks and the graph's requested versions.
func (r *selectionResolver) buildDepGraph(ctx context.Context, rootModule *ModuleInfo) (*selection.DepGraph, map[string]*ModuleInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	modules := make(map[selection.ModuleKey]*selection.Module)
	moduleInfoCache := make(map[string]*ModuleInfo)
	overrideMap := overrideIndex(rootModule.Overrides)
	r.unfetched = make(map[string]string)
	r.originalDeps = nil
	if r.options.IncludeUnusedModules {
		r.originalDeps = make(map[selection.ModuleKey][]selection.DepSpec)
	}

	buildDepSpecs := func(deps []Dependency, isRoot bool) []selection.DepSpec {
		specs := r.buildDepSpecs(deps, isRoot, overrideMap)
		// Bazel rewrites every reference to the root module to the actual
		// root key, even when a dependency requests a different version.
		for i := range specs {
			if specs[i].Name == rootModule.Name {
				specs[i].Version = rootModule.Version
				specs[i].MaxCompatibilityLevel = -1
			}
		}
		return specs
	}

	// Create root module entry
	rootKey := selection.ModuleKey{
		Name:    rootModule.Name,
		Version: rootModule.Version,
	}

	rootDeps := buildDepSpecs(rootModule.Dependencies, true)
	if r.originalDeps != nil {
		r.originalDeps[rootKey] = r.buildDepSpecs(rootModule.Dependencies, true, nil)
	}
	rootDeps = r.addBuiltinBazelToolsDeps(modules, buildDepSpecs, rootDeps, rootModule.Name)

	rootNodepDeps := buildDepSpecs(rootModule.NodepDependencies, true)
	modules[rootKey] = &selection.Module{
		Key:         rootKey,
		Deps:        rootDeps,
		NodepDeps:   rootNodepDeps,
		CompatLevel: rootModule.CompatibilityLevel,
	}

	// BFS to fetch all transitive dependencies
	visited := make(map[selection.ModuleKey]bool)
	visited[rootKey] = true
	knownNames := map[string]bool{rootKey.Name: true}
	for _, dep := range rootDeps {
		knownNames[dep.Name] = true
	}
	pendingNodep := slices.Clone(rootNodepDeps)

	queue := make([]selection.DepSpec, len(rootDeps))
	copy(queue, rootDeps)

	var mu sync.Mutex
	var wg sync.WaitGroup
	errCh := make(chan error, 1)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Worker pool for concurrent fetching
	sem := make(chan struct{}, defaultMaxConcurrency)

	for {
		// Process all current queue items
		for {
			mu.Lock()
			if len(queue) == 0 {
				mu.Unlock()
				break
			}
			dep := queue[0]
			queue = queue[1:]
			mu.Unlock()

			key := dep.ToModuleKey()

			mu.Lock()
			predefinedModule, predefined := modules[key]
			mu.Unlock()
			if predefined {
				mu.Lock()
				if !visited[key] {
					visited[key] = true
					for _, d := range predefinedModule.Deps {
						knownNames[d.Name] = true
						dk := d.ToModuleKey()
						if !visited[dk] {
							queue = append(queue, d)
						}
					}
					pendingNodep = append(pendingNodep, predefinedModule.NodepDeps...)
				}
				mu.Unlock()
				continue
			}

			// Check if this should skip registry fetch (git/local/archive override)
			if override, ok := overrideMap[dep.Name]; ok {
				switch override.Type {
				case overrideTypeGit, overrideTypeLocalPath, overrideTypeArchive:
					localModule, stubbed, err := r.loadSourceOverride(ctx, override)
					if err != nil {
						cancel()
						wg.Wait()
						return nil, nil, fmt.Errorf("resolve override for %s: %w", dep.Name, err)
					}
					key = selection.ModuleKey{Name: dep.Name, Version: ""}
					localDeps := r.appendBuiltinDeps(buildDepSpecs(localModule.Dependencies, false), dep.Name)
					localNodepDeps := buildDepSpecs(localModule.NodepDependencies, false)
					mu.Lock()
					if stubbed {
						r.unfetched[dep.Name] = override.Type
					}
					moduleInfoCache[dep.Name+"@"] = localModule
					if !visited[key] {
						visited[key] = true
						if r.originalDeps != nil {
							r.originalDeps[key] = r.buildDepSpecs(localModule.Dependencies, false, nil)
						}
						modules[key] = &selection.Module{Key: key, Deps: localDeps, NodepDeps: localNodepDeps, CompatLevel: localModule.CompatibilityLevel}
						for _, d := range localDeps {
							knownNames[d.Name] = true
							if !visited[d.ToModuleKey()] {
								queue = append(queue, d)
							}
						}
						pendingNodep = append(pendingNodep, localNodepDeps...)
					}
					mu.Unlock()
					continue
				case overrideTypeSingleVersion:
					if override.Version != "" {
						key = selection.ModuleKey{Name: dep.Name, Version: registrytypes.NormalizeVersion(override.Version)}
					}
				}
			}

			mu.Lock()
			if visited[key] {
				mu.Unlock()
				continue
			}
			visited[key] = true
			mu.Unlock()

			// Fetch module info from registry
			wg.Add(1)
			go func(k selection.ModuleKey) {
				defer wg.Done()

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}

				// Check if there's a registry override for this module.
				registryToUse := r.registry
				if override, ok := overrideMap[k.Name]; ok && override.Registry != "" {
					registryToUse = resolutionRegistry(r.options, sharedRegistryFileTrace(r.registry), override.Registry)
				}
				moduleInfo, err := r.fetchModuleWithProgress(ctx, registryToUse, k.Name, k.Version)
				if err != nil {
					select {
					case errCh <- fmt.Errorf("fetch %s@%s: %w", k.Name, k.Version, err):
						cancel()
					default:
					}
					return
				}

				deps := r.appendBuiltinDeps(buildDepSpecs(moduleInfo.Dependencies, false), k.Name)
				nodepDeps := buildDepSpecs(moduleInfo.NodepDependencies, false)

				mu.Lock()
				// Kept for the post-resolution Bazel compatibility check and the
				// graph's requested versions.
				moduleInfoCache[k.Name+"@"+k.Version] = moduleInfo
				if r.originalDeps != nil {
					r.originalDeps[k] = r.buildDepSpecs(moduleInfo.Dependencies, false, nil)
				}
				modules[k] = &selection.Module{
					Key:         k,
					Deps:        deps,
					NodepDeps:   nodepDeps,
					CompatLevel: moduleInfo.CompatibilityLevel,
				}
				// Add new deps to queue
				for _, d := range deps {
					knownNames[d.Name] = true
					dk := d.ToModuleKey()
					if !visited[dk] {
						queue = append(queue, d)
					}
				}
				pendingNodep = append(pendingNodep, nodepDeps...)
				mu.Unlock()
			}(key)
		}

		// Wait for all workers to finish processing current batch
		wg.Wait()

		// A nodep requirement becomes eligible only after its module name is
		// discovered through an ordinary edge. Repeat after every batch so a
		// delayed ordinary dependency can activate an earlier nodep requirement.
		mu.Lock()
		remaining := pendingNodep[:0]
		for _, dep := range pendingNodep {
			if knownNames[dep.Name] {
				if !visited[dep.ToModuleKey()] {
					queue = append(queue, dep)
				}
			} else {
				remaining = append(remaining, dep)
			}
		}
		pendingNodep = remaining
		hasMore := len(queue) > 0
		mu.Unlock()

		if !hasMore {
			break
		}
	}

	// Check for errors
	select {
	case err := <-errCh:
		return nil, nil, err
	default:
	}

	// Propagate context cancellation/timeout.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	return &selection.DepGraph{
		Modules: modules,
		RootKey: rootKey,
	}, moduleInfoCache, nil
}

// verifyOverrideModules rejects unused root overrides as Bazel does after
// discovery, before selection prunes versions.
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/BazelModuleResolutionFunction.java
func verifyOverrideModules(depGraph *selection.DepGraph, overrides map[string]selection.Override) error {
	if len(overrides) == 0 {
		return nil
	}
	discovered := make(map[string]bool)
	for key := range depGraph.Modules {
		discovered[key.Name] = true
	}
	var missing []string
	for name := range overrides {
		if !discovered[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return &BadModuleError{Message: fmt.Sprintf("the root module specifies overrides on nonexistent module(s): %s", strings.Join(missing, ", "))}
	}
	return nil
}

// convertOverrides converts gobzlmod.Override to selection.Override.
func convertOverrides(overrides []Override) map[string]selection.Override {
	result := make(map[string]selection.Override)
	for _, o := range overrides {
		switch o.Type {
		case overrideTypeSingleVersion:
			result[o.ModuleName] = &selection.SingleVersionOverride{
				Version:  registrytypes.NormalizeVersion(o.Version),
				Registry: o.Registry,
			}
		case overrideTypeMultiple:
			versions := slices.Clone(o.Versions)
			for i, v := range versions {
				versions[i] = registrytypes.NormalizeVersion(v)
			}
			result[o.ModuleName] = &selection.MultipleVersionOverride{
				Versions: versions,
				Registry: o.Registry,
			}
		case overrideTypeGit, overrideTypeLocalPath, overrideTypeArchive:
			result[o.ModuleName] = &selection.NonRegistryOverride{
				Type: o.Type,
				Path: o.Path,
			}
		}
	}
	return result
}

// buildResult converts selection.Result to selectionResult.
func (r *selectionResolver) buildResult(ctx context.Context, result *selection.Result, rootModule *ModuleInfo, moduleInfoCache map[string]*ModuleInfo) (*ResolutionList, error) {
	defaultRegistry := r.registry.BaseURL()
	overridesByModule := overrideIndex(rootModule.Overrides)

	selectedGraph := result.ResolvedGraph
	sourceGraph := selectedGraph
	if r.options.IncludeUnusedModules {
		selectedGraph = result.UnprunedGraph
		sourceGraph = augmentModuleGraph(selectedGraph, r.originalDeps)
	}

	// Bazel's graph command traverses the selected edges (and original edges
	// with --include_unused) from the root, filtering built-in keys at every
	// step. Discovered but unreachable nodes must never leak into the view.
	rootKey := selection.ModuleKey{Name: rootModule.Name, Version: rootModule.Version}
	prodStarts, devStarts, builtinStarts := computeReachabilityFronts(rootModule, selectedGraph[rootKey].Deps, r.options.IncludeDevDeps)
	if r.options.IncludeUnusedModules {
		originalProd, originalDev, _ := computeReachabilityFronts(rootModule, r.originalDeps[rootKey], r.options.IncludeDevDeps)
		prodStarts = append(prodStarts, originalProd...)
		devStarts = append(devStarts, originalDev...)
	}
	allow := func(key selection.ModuleKey) bool {
		return r.options.IncludeBuiltinModules || !r.isBuiltinKey(key)
	}
	prodReachable := computeReachableKeys(sourceGraph, prodStarts, rootKey, allow)
	devReachable := computeReachableKeys(sourceGraph, devStarts, rootKey, allow)
	builtinReachable := computeReachableKeys(sourceGraph, builtinStarts, rootKey, allow)
	visible := make(map[selection.ModuleKey]bool, len(sourceGraph))
	mapsCopyInto(visible, prodReachable)
	mapsCopyInto(visible, devReachable)
	mapsCopyInto(visible, builtinReachable)
	isVisible := func(key selection.ModuleKey) bool {
		return key != rootKey && visible[key]
	}

	// Pre-compute reverse-dependency index in O(n*d) for efficient requiredBy lookup.
	reverseIndex := make(map[selection.ModuleKey][]selection.ModuleKey)
	for depKey, depModule := range sourceGraph {
		if depKey == rootKey {
			continue
		}
		for _, dep := range depModule.Deps {
			dk := dep.ToModuleKey()
			reverseIndex[dk] = append(reverseIndex[dk], depKey)
		}
	}

	resolved := &ResolutionList{
		Modules:       make([]ModuleToResolve, 0, len(sourceGraph)),
		RootEvaluated: rootModule.Evaluated,
	}

	for key, module := range sourceGraph {
		if !isVisible(key) {
			continue
		}

		registryURL := registryURLForModule(defaultRegistry, key.Name, overridesByModule)
		// For multi-registry chains, get the actual registry that provided this module.
		if chain, ok := r.registry.(*registryChain); ok && registryURL == defaultRegistry {
			if moduleRegistry := chain.GetRegistryForVersion(key.Name, key.Version); moduleRegistry != "" {
				registryURL = moduleRegistry
			}
		}
		_, loaded := selectedGraph[key]
		if r.isBuiltinKey(key) || !loaded {
			registryURL = ""
		}

		dependencies := make([]string, 0, len(module.Deps))
		dependencyKeys := make([]string, 0, len(module.Deps))
		for _, dep := range module.Deps {
			depKey := dep.ToModuleKey()
			if !isVisible(depKey) {
				continue
			}
			dependencies = append(dependencies, dep.Name)
			dependencyKeys = append(dependencyKeys, depKey.String())
		}

		// Look up requiredBy from pre-computed reverse index.
		requiredBy := make([]string, 0)
		for _, reqKey := range reverseIndex[key] {
			if isVisible(reqKey) {
				requiredBy = append(requiredBy, reqKey.String())
			}
		}

		slices.Sort(requiredBy)
		isDevDep := devReachable[key] && !prodReachable[key] && !builtinReachable[key]
		_, used := result.ResolvedGraph[key]
		unused := !used
		_, depsUnknown := r.unfetched[key.Name]
		info := moduleInfoCache[key.Name+"@"+key.Version]

		resolved.Modules = append(resolved.Modules, ModuleToResolve{
			Name:           key.Name,
			Version:        key.Version,
			Evaluated:      info != nil && info.Evaluated,
			Registry:       registryURL,
			DevDependency:  isDevDep,
			Dependencies:   dependencies,
			DependencyKeys: dependencyKeys,
			RequiredBy:     requiredBy,
			Unused:         unused,

			DependenciesUnknown: depsUnknown || !loaded,
		})
	}

	slices.SortFunc(resolved.Modules, func(a, b ModuleToResolve) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Version, b.Version)
	})
	// Selection merges versions over every discovered module (Selection.run,
	// Bazel 9.3.3: https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/Selection.java#L286-L291),
	// so a stub's unknown dependencies could have raised versions even when
	// the stub itself was pruned: warn for every stub.
	resolved.UnfetchedOverrides = slices.Sorted(maps.Keys(r.unfetched))
	for _, name := range resolved.UnfetchedOverrides {
		resolved.Warnings = append(resolved.Warnings, fmt.Sprintf(
			"%s: %s_override source was not fetched; its dependencies are unknown, so other modules may be listed at lower versions than Bazel selects",
			name, r.unfetched[name]))
	}

	resolved.Graph = buildSelectionGraph(rootModule, sourceGraph, prodStarts, devStarts, builtinStarts, visible, allow)
	annotateSelectionGraph(resolved.Graph, rootModule, moduleInfoCache, selectedGraph, r.options.IncludeDevDeps, r.options.IncludeUnusedModules, devReachable, prodReachable, builtinReachable)
	moduleDepths := calculateModuleDepthsSelection(resolved.Graph)
	for i := range resolved.Modules {
		key := graph.ModuleKey{Name: resolved.Modules[i].Name, Version: resolved.Modules[i].Version}
		resolved.Modules[i].Depth = moduleDepths[key]
	}

	// Check field version compatibility if a Bazel version is specified.
	if r.options.BazelVersion != "" {
		fieldWarnings := checkFieldCompatibility(rootModule, r.options.BazelVersion)
		resolved.Summary.FieldWarnings = append(resolved.Summary.FieldWarnings, fieldWarnings...)
	}

	if err := r.applySelectedModuleChecks(ctx, resolved, result, rootModule, moduleInfoCache); err != nil {
		return nil, err
	}

	return resolved, nil
}

// isBuiltinKey mirrors ModExecutor.isBuiltin (Bazel 7.0.0 and 9.3.3).
// The local_config_platform builtin was removed in Bazel 9.
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/modcommand/ModExecutor.java
func (r *selectionResolver) isBuiltinKey(key selection.ModuleKey) bool {
	return key.Version == "" && (key.Name == builtinBazelToolsModule ||
		(key.Name == builtinLocalConfigPlatformModule && includeVisibleLocalConfigPlatform(r.options.BazelVersion)))
}

// augmentModuleGraph combines each module's selected and original dependencies.
// BazelModuleInspectorFunction.computeAugmentedGraph (Bazel 9.3.3) also
// creates unloaded nodes for original coordinates rewritten by an override.
// These nodes are inspection-only and must not cause more discovery IO.
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/BazelModuleInspectorFunction.java
func augmentModuleGraph(selected map[selection.ModuleKey]*selection.Module,
	original map[selection.ModuleKey][]selection.DepSpec) map[selection.ModuleKey]*selection.Module {
	augmented := make(map[selection.ModuleKey]*selection.Module, len(selected))
	for key, module := range selected {
		deps := make([]selection.DepSpec, 0, len(module.Deps)+len(original[key]))
		seen := make(map[selection.ModuleKey]bool, cap(deps))
		for _, group := range [][]selection.DepSpec{module.Deps, original[key]} {
			for _, dep := range group {
				depKey := dep.ToModuleKey()
				if !seen[depKey] {
					deps = append(deps, dep)
					seen[depKey] = true
				}
				if _, loaded := selected[depKey]; !loaded {
					augmented[depKey] = &selection.Module{Key: depKey}
				}
			}
		}
		copyModule := *module
		copyModule.Deps = deps
		augmented[key] = &copyModule
	}
	return augmented
}

// computeReachabilityFronts classifies the root module's direct dependencies
// into production, dev, and builtin (bazel_tools) "fronts" -- the BFS
// starting points computeReachableKeys uses to determine, for every module in
// sourceGraph, whether it is a production dependency, a dev-only dependency,
// or only reachable through the builtin bazel_tools module. A dep counts as
// dev-only when it is declared with dev_dependency=True and is not also
// declared as a production dep (Bazel allows both on the same module name).
func computeReachabilityFronts(
	rootModule *ModuleInfo,
	rootDeps []selection.DepSpec,
	includeDev bool,
) (prodStarts, devStarts, builtinStarts []selection.ModuleKey) {
	// Discovery filters dev edges, and selection preserves the order of
	// ordinary edges. Match each declaration to its selected coordinate:
	// separate aliases may select different versions of the same module.
	i := 0
	for _, declared := range rootModule.Dependencies {
		if declared.DevDependency && !includeDev {
			continue
		}
		if i >= len(rootDeps) {
			break
		}
		key := rootDeps[i].ToModuleKey()
		i++
		if declared.DevDependency {
			devStarts = append(devStarts, key)
		} else {
			prodStarts = append(prodStarts, key)
		}
	}
	for _, dep := range rootDeps[i:] {
		if dep.Version == "" && (dep.Name == builtinBazelToolsModule || dep.Name == builtinLocalConfigPlatformModule) {
			builtinStarts = append(builtinStarts, dep.ToModuleKey())
		}
	}
	return prodStarts, devStarts, builtinStarts
}

func computeReachableKeys(
	depGraph map[selection.ModuleKey]*selection.Module,
	starts []selection.ModuleKey,
	rootKey selection.ModuleKey,
	allow func(selection.ModuleKey) bool,
) map[selection.ModuleKey]bool {
	reachable := make(map[selection.ModuleKey]bool, len(starts))
	queue := make([]selection.ModuleKey, 0, len(starts))
	for _, k := range starts {
		if allow(k) && !reachable[k] {
			reachable[k] = true
			queue = append(queue, k)
		}
	}

	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if key == rootKey {
			continue // Root is already visited by Bazel's graph traversal.
		}
		module, ok := depGraph[key]
		if !ok {
			continue
		}
		for _, dep := range module.Deps {
			depKey := dep.ToModuleKey()
			if allow(depKey) && !reachable[depKey] {
				reachable[depKey] = true
				queue = append(queue, depKey)
			}
		}
	}
	return reachable
}

func buildSelectionGraph(
	rootModule *ModuleInfo,
	sourceGraph map[selection.ModuleKey]*selection.Module,
	prodStarts, devStarts, builtinStarts []selection.ModuleKey,
	visible map[selection.ModuleKey]bool,
	allow func(selection.ModuleKey) bool,
) *graph.Graph {
	rootKey := graph.ModuleKey{Name: rootModule.Name, Version: rootModule.Version}

	rootDeps := make([]graph.ModuleKey, 0, len(prodStarts)+len(devStarts)+len(builtinStarts))
	rootSeen := make(map[graph.ModuleKey]bool)
	appendRootDep := func(key selection.ModuleKey) {
		// graph.ModuleKey is a type alias for selection.ModuleKey (see
		// graph/types.go), so this is a same-type assignment, not a
		// conversion.
		gk := key
		if allow(gk) && visible[gk] && !rootSeen[gk] {
			rootSeen[gk] = true
			rootDeps = append(rootDeps, gk)
		}
	}
	for _, key := range prodStarts {
		appendRootDep(key)
	}
	for _, key := range devStarts {
		appendRootDep(key)
	}
	for _, key := range builtinStarts {
		appendRootDep(key)
	}

	modules := []graph.SimpleModule{{
		Name:         rootModule.Name,
		Version:      rootModule.Version,
		Dependencies: rootDeps,
	}}
	for key, module := range sourceGraph {
		if key == (selection.ModuleKey{Name: rootModule.Name, Version: rootModule.Version}) {
			continue
		}
		if !visible[key] {
			continue
		}
		deps := make([]graph.ModuleKey, 0, len(module.Deps))
		for _, dep := range module.Deps {
			depKey := dep.ToModuleKey()
			if !visible[depKey] || !allow(depKey) {
				continue
			}
			// depKey is already a graph.ModuleKey: the two types are aliased.
			deps = append(deps, depKey)
		}
		modules = append(modules, graph.SimpleModule{
			Name:          key.Name,
			Version:       key.Version,
			Dependencies:  deps,
			DevDependency: false,
		})
	}
	return graph.Build(rootKey, modules)
}

// annotateSelectionGraph records, on each node of g, the version every
// dependent's MODULE.bazel requested (before selection and overrides), and
// whether the module is reachable only through root dev dependencies.
func annotateSelectionGraph(g *graph.Graph, root *ModuleInfo, infos map[string]*ModuleInfo,
	sourceGraph map[selection.ModuleKey]*selection.Module, includeRootDev, includeUnused bool,
	devReachable, prodReachable, builtinReachable map[selection.ModuleKey]bool,
) {
	for key, node := range g.Modules {
		node.DevDependency = !node.IsRoot && devReachable[key] && !prodReachable[key] && !builtinReachable[key]
		info := infos[key.Name+"@"+key.Version]
		if node.IsRoot {
			info = root
		}
		selected := sourceGraph[key]
		if info == nil || selected == nil {
			continue
		}
		visibleDeps := make(map[graph.ModuleKey]bool, len(node.Dependencies))
		for _, dep := range node.Dependencies {
			visibleDeps[dep] = true
		}
		i := 0
		for _, declared := range info.Dependencies {
			if declared.DevDependency && (!node.IsRoot || !includeRootDev) {
				continue
			}
			if i >= len(selected.Deps) {
				break
			}
			depKey := selected.Deps[i].ToModuleKey()
			i++
			if visibleDeps[depKey] {
				if node.RepositoryAliases == nil {
					node.RepositoryAliases = make(map[string]graph.ModuleKey)
				}
				repoName := cmp.Or(declared.RepoName, declared.Name)
				node.RepositoryAliases[repoName] = depKey
			}
			requestedKeys := []graph.ModuleKey{depKey}
			if includeUnused {
				originalKey := graph.ModuleKey{Name: declared.Name, Version: registrytypes.NormalizeVersion(declared.Version)}
				if originalKey != depKey {
					requestedKeys = append(requestedKeys, originalKey)
				}
			}
			for _, requestedKey := range requestedKeys {
				if target := g.Modules[requestedKey]; target != nil && visibleDeps[requestedKey] {
					// The graph stores one request per dependent. When two
					// aliases converge, retain the lowest requested version.
					if prev, ok := target.RequestedVersions[key]; !ok || version.Compare(declared.Version, prev) < 0 {
						target.RequestedVersions[key] = declared.Version
					}
				}
			}
		}
	}
}

func calculateModuleDepthsSelection(g *graph.Graph) map[graph.ModuleKey]int {
	// The nil check has to come first: len(g.Modules) dereferences g, so this
	// guard used to sit one line below the dereference it was protecting and a
	// nil graph panicked before ever reaching it.
	if g == nil {
		return map[graph.ModuleKey]int{}
	}
	depths := make(map[graph.ModuleKey]int, len(g.Modules))
	queue := []graph.ModuleKey{g.Root}
	depths[g.Root] = 0
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		node := g.Get(key)
		if node == nil {
			continue
		}
		for _, dep := range node.Dependencies {
			if _, seen := depths[dep]; seen {
				continue
			}
			depths[dep] = depths[key] + 1
			queue = append(queue, dep)
		}
	}
	return depths
}

func mapsCopyInto(dst, src map[selection.ModuleKey]bool) {
	for key := range src {
		dst[key] = true
	}
}
