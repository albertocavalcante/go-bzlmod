// Package gobzlmod provides a Go library for Bazel module dependency resolution
// using Minimal Version Selection (MVS).
//
// Static discovery supports literal selecting declarations and explicitly rejects
// unsupported inputs. Selection follows Bazel's version groups and overrides;
// full Bazel evaluation and augmented-graph parity remain outside this contract.
//
// # Overview
//
// The package provides three main components:
//
//   - Parser: Parses MODULE.bazel files to extract module information
//   - Registry: Fetches module metadata from Bazel Central Registry (BCR)
//   - Resolver: Resolves transitive dependencies using MVS or Bazel's selection algorithm
//
// # Quick Start
//
// The simplest way to resolve dependencies:
//
//	// From MODULE.bazel content
//	result, err := gobzlmod.Resolve(ctx, gobzlmod.ContentSource(content), gobzlmod.WithDevDeps())
//
//	// From a file
//	result, err := gobzlmod.Resolve(ctx, gobzlmod.FileSource("MODULE.bazel"))
//
//	// From a registry module
//	result, err := gobzlmod.Resolve(ctx, gobzlmod.RegistrySource{Name: "rules_go", Version: "0.50.0"})
//
//	// With options
//	result, err := gobzlmod.Resolve(ctx, gobzlmod.ContentSource(content),
//	    gobzlmod.WithRegistries("https://registry.example.com", gobzlmod.DefaultRegistry),
//	    gobzlmod.WithTimeout(30*time.Second),
//	)
//
// # Registry Configuration
//
// By default, the Bazel Central Registry (BCR) is used. For private registries:
//
//	result, err := gobzlmod.Resolve(ctx, src,
//	    gobzlmod.WithRegistries(
//	        "https://private.example.com",  // Try first
//	        gobzlmod.DefaultRegistry,        // Fall back to BCR
//	    ),
//	)
//
// # Yanked Version Handling
//
// The library supports detecting and handling yanked versions:
//
//	result, err := gobzlmod.Resolve(ctx, src,
//	    gobzlmod.WithYankedCheck(true),
//	    gobzlmod.WithYankedBehavior(gobzlmod.YankedVersionError),
//	)
//
// # Thread Safety
//
// Registry clients support concurrent reads and cache clearing. Callers must
// synchronize shared mutable options, result values, caches, and progress handlers.
package gobzlmod

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/albertocavalcante/go-bzlmod/registry"
	"github.com/albertocavalcante/go-bzlmod/selection"
)

// ModuleSource represents a source of MODULE.bazel content for resolution.
// This is a marker interface implemented by ContentSource, FileSource, and RegistrySource.
type ModuleSource interface {
	moduleSource() // marker method
}

// ContentSource resolves from MODULE.bazel content provided as a string.
// It has no directory to read included files from, so include() returns
// errors.ErrUnsupported; use FileSource for such modules.
type ContentSource string

func (ContentSource) moduleSource() {}

// FileSource resolves from a MODULE.bazel file at the given path, following
// its include() calls relative to the file's directory. Dev dependency
// includes are followed only with WithDevDeps.
type FileSource string

func (FileSource) moduleSource() {}

// RegistrySource resolves a module from a registry by name and version.
type RegistrySource struct {
	Name    string
	Version string
}

func (RegistrySource) moduleSource() {}

// Resolve resolves dependencies from the given module source.
// This is the primary API for dependency resolution.
//
// Example usage:
//
//	// From MODULE.bazel content
//	result, err := Resolve(ctx, ContentSource(content), WithDevDeps())
//
//	// From a file
//	result, err := Resolve(ctx, FileSource("MODULE.bazel"), WithTimeout(30*time.Second))
//
//	// From a registry module
//	result, err := Resolve(ctx, RegistrySource{Name: "rules_go", Version: "0.50.0"})
func Resolve(ctx context.Context, src ModuleSource, opts ...Option) (*ResolutionList, error) {
	o, err := applyOptions(opts...)
	if err != nil {
		return nil, fmt.Errorf("invalid options: %w", err)
	}

	switch s := src.(type) {
	case ContentSource:
		return resolveInternal(ctx, string(s), o)
	case FileSource:
		return ResolveFile(ctx, string(s), o)
	case RegistrySource:
		return resolveModuleInternal(ctx, s.Name, s.Version, o)
	default:
		return nil, fmt.Errorf("unsupported module source type: %T", src)
	}
}

// ResolveContent resolves dependencies from MODULE.bazel content.
//
// Deprecated: Use Resolve with ContentSource instead.
//
// Uses BCR by default if opts.Registries is empty.
func ResolveContent(ctx context.Context, moduleContent string, opts ResolutionOptions) (*ResolutionList, error) {
	return resolveInternal(ctx, moduleContent, opts)
}

// resolveInternal is the internal implementation for content-based resolution.
func resolveInternal(ctx context.Context, moduleContent string, opts ResolutionOptions) (*ResolutionList, error) {
	return runResolution(ctx, opts, func() (*ResolutionList, error) { return resolveContentRaw(ctx, moduleContent, opts) })
}

func resolveContentRaw(ctx context.Context, moduleContent string, opts ResolutionOptions) (*ResolutionList, error) {
	moduleInfo, err := parseEvaluatedContent(ctx, "MODULE.bazel", []byte(moduleContent), "", false, !opts.IncludeDevDeps, false, opts.BazelVersion, opts.ModuleEvaluator)
	if err != nil {
		return nil, fmt.Errorf("parse module content: %w", err)
	}

	reg := buildRegistry(opts)
	return (&selectionResolver{registry: reg, options: opts}).Resolve(ctx, moduleInfo)
}

// ResolveFile resolves dependencies from a MODULE.bazel file.
//
// Deprecated: Use Resolve with FileSource instead.
//
// Uses BCR by default if opts.Registries is empty.
func ResolveFile(ctx context.Context, moduleFilePath string, opts ResolutionOptions) (*ResolutionList, error) {
	return runResolution(ctx, opts, func() (*ResolutionList, error) { return resolveFileRaw(ctx, moduleFilePath, opts) })
}

func resolveFileRaw(ctx context.Context, moduleFilePath string, opts ResolutionOptions) (*ResolutionList, error) {
	moduleInfo, err := parseEvaluatedFile(ctx, moduleFilePath, !opts.IncludeDevDeps, false, false, opts.BazelVersion, opts.ModuleEvaluator)
	if err != nil {
		return nil, fmt.Errorf("parse module file: %w", err)
	}

	// Resolve relative local_path_override paths against the MODULE.bazel file location.
	resolveLocalPathOverrides(moduleInfo, moduleFilePath)

	reg := buildRegistry(opts)
	return (&selectionResolver{registry: reg, options: opts}).Resolve(ctx, moduleInfo)
}

// ResolveModule resolves a module from the registry and returns its complete dependency graph.
//
// Deprecated: Use Resolve with RegistrySource instead.
//
// Unlike Resolve/ResolveFile which resolve dependencies OF a root module (excluding the root),
// ResolveModule resolves a specific module BY its coordinate and includes it in the result.
//
// The target module has Depth=0. Results are sorted by name; use result.Module(name)
// to access the target. Its direct dependencies have Depth=1, etc.
//
// This is useful for:
//   - Exploring what a module will bring into your project
//   - Pre-fetching all modules needed before adding a dependency
//   - Analyzing the complete dependency tree of any BCR module
//
// Example:
//
//	result, err := gobzlmod.ResolveModule(ctx, "rules_go", "0.50.0", opts)
//	// result.Module("rules_go") is the target at Depth=0
func ResolveModule(ctx context.Context, name, version string, opts ResolutionOptions) (*ResolutionList, error) {
	return resolveModuleInternal(ctx, name, version, opts)
}

// resolveModuleInternal is the internal implementation for registry-based resolution.
func resolveModuleInternal(ctx context.Context, name, version string, opts ResolutionOptions) (*ResolutionList, error) {
	return runResolution(ctx, opts, func() (*ResolutionList, error) { return resolveModuleRaw(ctx, name, version, opts) })
}

func resolveModuleRaw(ctx context.Context, name, version string, opts ResolutionOptions) (*ResolutionList, error) {
	// Bazel's Version identity and registry directory omit build metadata.
	// Invalid input is unchanged by NormalizeVersion and rejected by the registry.
	version = registry.NormalizeVersion(version)
	reg := buildRegistry(opts)
	cfg := registryEvaluationFor(opts)
	cfg.rootName, cfg.rootVersion = name, version
	configureRegistryEvaluator(reg, cfg)
	resolver := &selectionResolver{registry: reg, options: opts}

	// Fetch the module's MODULE.bazel from registry
	moduleInfo, err := resolver.fetchModuleWithProgress(ctx, reg, name, version)
	if err != nil {
		return nil, fmt.Errorf("fetch module %s@%s: %w", name, version, err)
	}

	// Resolve dependencies (treats moduleInfo as root)
	result, err := resolver.Resolve(ctx, moduleInfo)
	if err != nil {
		return nil, fmt.Errorf("resolve dependencies for %s@%s: %w", name, version, err)
	}

	// Determine the registry URL for the target module
	registryURL := reg.BaseURL()
	if chain, ok := reg.(*registryChain); ok {
		if moduleReg := chain.GetRegistryForVersion(name, version); moduleReg != "" {
			registryURL = moduleReg
		}
	}

	// Build the target module's direct dependencies list (modules with Depth=1)
	var directDeps, directKeys []string
	for _, m := range result.Modules {
		if m.Depth == 1 {
			directDeps = append(directDeps, m.Name)
			directKeys = append(directKeys, (selection.ModuleKey{Name: m.Name, Version: m.Version}).String())
		}
	}

	// Create the target module entry
	targetModule := ModuleToResolve{
		Name:           name,
		Version:        version,
		Evaluated:      moduleInfo.Evaluated,
		Registry:       registryURL,
		Depth:          0,
		Dependencies:   directDeps,
		DependencyKeys: directKeys,
		RequiredBy:     nil, // Root module isn't required by anything
	}

	// Apply metadata checks to the target module as well.
	if opts.CheckYanked || opts.WarnDeprecated {
		targetList := &ResolutionList{Modules: []ModuleToResolve{targetModule}}
		checkModuleMetadata(ctx, reg, opts, targetList)
		targetModule = targetList.Modules[0]
		result.Warnings = append(result.Warnings, targetList.Warnings...)
	}

	// Apply Bazel compatibility checks to the target module as well.
	if opts.BazelCompatibilityMode != BazelCompatibilityOff &&
		opts.BazelVersion != "" &&
		len(moduleInfo.BazelCompatibility) > 0 {
		markModuleBazelCompatibility(&targetModule, moduleInfo.BazelCompatibility, opts.BazelVersion)
	}

	// RegistrySource includes its target, so trace its source as well as deps.
	traceTarget := &ResolutionList{Modules: []ModuleToResolve{targetModule}}
	if err := enrichResolutionList(ctx, reg, opts, nil, traceTarget); err != nil {
		return nil, err
	}
	targetModule = traceTarget.Modules[0]
	if opts.TraceRegistryFiles {
		result.RegistryFileHashes = collectRegistryFileHashes(reg)
	}

	// Insert target module, recompute summary, and apply behaviors.
	// Use a single-module list for the target so shared functions don't
	// duplicate warnings already emitted for the resolved modules.
	result.Modules = append(result.Modules, targetModule)
	slices.SortFunc(result.Modules, func(a, b ModuleToResolve) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Version, b.Version)
	})
	computeSummary(result)

	targetList := &ResolutionList{Modules: []ModuleToResolve{targetModule}}
	computeSummary(targetList)
	if err := applyYankedBehavior(targetList, opts); err != nil {
		return nil, err
	}
	applyDeprecatedWarnings(targetList, opts)
	// Root compatibility was checked during resolution, including its warning.
	result.Warnings = append(result.Warnings, targetList.Warnings...)

	return result, nil
}

// resolveLocalPathOverrides resolves relative local_path_override paths
// against the MODULE.bazel file location. This ensures the selection
// resolver can find local override modules regardless of working directory.
func resolveLocalPathOverrides(moduleInfo *ModuleInfo, moduleFilePath string) {
	baseDir := filepath.Dir(moduleFilePath)
	for i := range moduleInfo.Overrides {
		o := &moduleInfo.Overrides[i]
		if o.Type == overrideTypeLocalPath && o.Path != "" && !filepath.IsAbs(o.Path) {
			o.Path = filepath.Join(baseDir, o.Path)
		}
	}
}

// registryFromOptions creates a registry from ResolutionOptions.
// Uses BCR if no registries are specified.
func registryFromOptions(opts ResolutionOptions) Registry {
	if len(opts.Registries) == 0 {
		return registryWithAllOptions(opts.HTTPClient, opts.Cache, opts.Timeout, opts.Logger)
	}
	return registryWithAllOptions(opts.HTTPClient, opts.Cache, opts.Timeout, opts.Logger, opts.Registries...)
}
