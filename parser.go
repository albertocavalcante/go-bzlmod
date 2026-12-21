// Package gobzlmod provides parsing and resolution of Bazel module dependencies.
//
// This package implements parsing of MODULE.bazel files following Bazel's bzlmod
// specification. The parsing logic is based on Bazel's ModuleFileGlobals, which
// defines the built-in functions available in MODULE.bazel files.
//
// Reference: ModuleFileGlobals.java
// See: https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
package gobzlmod

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/albertocavalcante/go-bzlmod-ast/buildutil"
	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

const (
	directiveModule                = "module"
	directiveBazelDep              = "bazel_dep"
	directiveSingleVersion         = "single_version_override"
	directiveMultipleVersion       = "multiple_version_override"
	directiveLocalPath             = "local_path_override"
	directiveGit                   = "git_override"
	directiveArchive               = "archive_override"
	directiveInclude               = "include"
	literalTrue                    = "True"
	literalFalse                   = "False"
	attributeName                  = "name"
	attributeBazelCompatibility    = "bazel_compatibility"
	attributeVersion               = "version"
	attributeModuleName            = "module_name"
	attributeCompatibilityLevel    = "compatibility_level"
	attributeMaxCompatibilityLevel = "max_compatibility_level"
	attributeDevDependency         = "dev_dependency"
	attributeRepoName              = "repo_name"
)

// bazelCompatibilityPattern validates bazel_compatibility entries.
// Format: (>=|<=|>|<|-)X.Y.Z where X, Y, Z are version numbers.
//
// Reference: ModuleFileGlobals.java lines 65-66
// See: https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
var bazelCompatibilityPattern = regexp.MustCompile(`^(>=|<=|>|<|-)(\d+\.){2}\d+$`)

// ParseModuleFile reads and parses a MODULE.bazel file from disk. Unlike
// ParseModuleContent, it follows include() calls as the root module does,
// dev_dependency ones too, reading included files relative to the file's
// directory.
//
// For more advanced parsing with error diagnostics and position information,
// use the ast package instead.
func ParseModuleFile(filename string) (*ModuleInfo, error) {
	return parseModuleFile(filename, false, true)
}

// ParseModuleContent parses the content of a MODULE.bazel file.
//
// The parser validates that:
//   - module() is called at most once (ModuleFileGlobals.java lines 166-168)
//   - module() is called before any other directives (ModuleFileGlobals.java lines 169-171)
//   - bazel_compatibility entries match the required format (ModuleFileGlobals.java lines 65-66)
func ParseModuleContent(content string) (*ModuleInfo, error) {
	return parseModule("MODULE.bazel", []byte(content))
}

// ParseRootModuleContent parses the content of a root MODULE.bazel, the one a
// user writes at the top of a workspace. Bazel accepts a root module without a
// module() call, so unlike ParseModuleContent this does not require one; Name
// and Version are empty in the result then. A module from a registry must still
// declare itself, so use ParseModuleContent for those.
//
// All other rules are those of ParseModuleContent, including that module() is
// called at most once and before any other directive. Calls this package does
// not know are ignored, so a misspelled module() reads as a root without one,
// where Bazel reports an undefined name.
func ParseRootModuleContent(content string) (*ModuleInfo, error) {
	return parseModuleContent("MODULE.bazel", []byte(content), false, "")
}

// ParseRegistryModuleContent parses the MODULE.bazel of version of a module
// that a registry serves. The version is the registry's coordinate and is
// authoritative: module()'s own version, which may be computed, is not read.
// Like the resolver, it ignores include() in such a module, where Bazel allows
// none, and a comprehension that declares only dev dependencies and overrides,
// which Bazel ignores in such a module. Forwarded metadata from inactive git
// and archive overrides is extracted when literal and inspectable. The version
// must not be empty; use
// ParseModuleContent when the coordinate is not known.
func ParseRegistryModuleContent(content, version string) (*ModuleInfo, error) {
	if version == "" {
		return nil, errors.New("parse registry module: the version is required")
	}
	return parseModuleWithRegistryVersion("MODULE.bazel", []byte(content), version)
}

// ResolvedSyntax parses a MODULE.bazel into its syntax tree and replaces, in
// every argument of every top-level statement, the names that were bound once
// at the top level to a literal by that literal (see the README for what counts
// as one). Positional arguments, as in use_repo(ext, REPO) and
// register_toolchains(TOOLCHAIN), keyword arguments, the arguments of an
// extension's tag calls and of a use_extension() inside another call are all
// covered, and a replaced value starts where the name it replaces did, so
// positions in the tree are positions in the file.
//
// The tree is the one this package's own parser reads, so a caller that reads
// it too (go-bzlmod-ast's ParseSyntax) sees the same values as ParseModuleContent
// does. Nothing is evaluated: what is still computed after resolution is still
// computed, and it is the caller's to report. include() is not followed.
func ResolvedSyntax(filename string, content []byte) (*build.File, error) {
	f, err := parseStaticSyntax(filename, content)
	if err != nil {
		return nil, err
	}
	if unsupported := resolveTopLevelConstants(f); unsupported != nil {
		return nil, unsupported
	}
	return f, nil
}

// ResolvedRegistrySyntax is ResolvedSyntax for the MODULE.bazel of a module
// that a registry serves, as ParseRegistryModuleContent reads it: include()
// calls that are dev_dependency ones and comprehensions that declare only dev
// dependencies and overrides are removed, because Bazel ignores them in such
// a module. Any other include() is a *BadModuleError, as Bazel rejects the
// module. version must not be empty.
func ResolvedRegistrySyntax(filename string, content []byte, version string) (*build.File, error) {
	if version == "" {
		return nil, errors.New("parse registry module: the version is required")
	}
	f, err := parseStaticSyntax(filename, content)
	if err != nil {
		return nil, err
	}
	return registryTree(f)
}

// registryTree applies to the syntax tree of a registry module what Bazel does
// with such a module. Names are resolved first, so a dev_dependency given as a
// constant is seen as the literal it is when deciding what Bazel ignores.
func registryTree(f *build.File) (*build.File, error) {
	return registryTreeWithRole(f, false)
}

func registryTreeWithRole(f *build.File, registryRoot bool) (*build.File, error) {
	if unsupported := resolveTopLevelConstants(f); unsupported != nil {
		return nil, unsupported
	}
	if hasInclude(f) {
		var err error
		if f, err = dropRegistryModuleIncludes(f); err != nil {
			return nil, err
		}
	}
	// A registry query uses its target as a pseudo-root. With an evaluator,
	// preserve computed overrides and dev declarations for role-aware discovery.
	if registryRoot {
		return f, nil
	}
	return dropIgnoredComprehensions(f), nil
}

func parseModule(filename string, content []byte) (*ModuleInfo, error) {
	return parseModuleWithRegistryVersion(filename, content, "")
}

// Registry coordinates are authoritative; module()'s self-reported version does
// not affect dependency discovery and can be computed in upstream sources.
func parseModuleWithRegistryVersion(filename string, content []byte, registryVersion string) (*ModuleInfo, error) {
	return parseModuleContent(filename, content, true, registryVersion)
}

// Source override fields forwarded to repository rules are only consumed in
// the root. Bazel 6.6 and 7.x also accepted scalar archive URLs; Bazel 8.0
// onward forwards the sequence attribute to http_archive.
type sourceOverridePolicy uint8

const (
	sourceOverrideActive sourceOverridePolicy = iota
	sourceOverrideInactive
	sourceOverrideLegacyURLs
)

func sourceOverridesForRole(inactive bool, bazelVersion string) sourceOverridePolicy {
	if inactive {
		return sourceOverrideInactive
	}
	if major, _, hasMinor := strings.Cut(bazelVersion, "."); hasMinor && (major == "6" || major == "7") {
		return sourceOverrideLegacyURLs
	}
	return sourceOverrideActive
}

// parseModuleContent is the one parser behind the exported entry points.
// requireModule is false only for a root module, which Bazel lets omit module().
func parseModuleContent(filename string, content []byte, requireModule bool, registryVersion string) (*ModuleInfo, error) {
	return parseModuleContentWithRegistryRole(filename, content, requireModule, registryVersion, false, sourceOverridesForRole(registryVersion != "", ""))
}

func parseModuleContentWithRegistryRole(filename string, content []byte, requireModule bool, registryVersion string, preserveIgnoredComprehensions bool, sourceOverrides sourceOverridePolicy) (*ModuleInfo, error) {
	f, err := parseStaticSyntax(filename, content)
	if err != nil {
		return nil, err
	}
	if registryVersion != "" {
		if f, err = registryTreeWithRole(f, preserveIgnoredComprehensions); err != nil {
			return nil, err
		}
	} else if unsupported := resolveTopLevelConstants(f); unsupported != nil {
		return nil, unsupported
	}
	info, err := extractModuleInfo(f, registryVersion, requireModule, sourceOverrides, nil)
	if err != nil {
		return nil, err
	}
	return info, nil
}

// extractModuleInfo extracts module information from parsed BUILD file.
// requireModule makes a missing module() an error; Bazel allows that only in a root module.
//
// This function processes the AST to extract module metadata and dependencies,
// implementing validation rules from Bazel's ModuleFileGlobals.
//
// Reference: ModuleFileGlobals.java
// See: https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
//
// origins names the included file each statement of f came from; a statement
// of the parsed file itself is not in it.
func extractModuleInfo(f *build.File, registryVersion string, requireModule bool, sourceOverrides sourceOverridePolicy, origins map[build.Expr]string) (*ModuleInfo, error) {
	info, err := extractModuleInfoFrom(f, registryVersion, requireModule, sourceOverrides)
	var u *UnsupportedInputError
	if errors.As(err, &u) && u.at != nil && len(origins) > 0 {
		for _, stmt := range f.Stmt {
			if file, ok := origins[stmt]; ok && holds(stmt, u.at) {
				u.File = file
				break
			}
		}
	}
	return info, err
}

// holds reports whether target is root or part of it.
func holds(root, target build.Expr) bool {
	found := false
	build.Walk(root, func(x build.Expr, _ []build.Expr) {
		if x == target {
			found = true
		}
	})
	return found
}

func extractModuleInfoFrom(f *build.File, registryVersion string, requireModule bool, sourceOverrides sourceOverridePolicy) (*ModuleInfo, error) {
	if err := validateDirectivePlacement(f); err != nil {
		return nil, err
	}
	info := &ModuleInfo{
		Dependencies:      []Dependency{},
		NodepDependencies: []Dependency{},
		Overrides:         []Override{},
	}

	foundModule := false
	// Track if we've seen any directive before module()
	// Reference: ModuleFileGlobals.java lines 169-171
	seenOtherDirective := false

	for _, stmt := range f.Stmt {
		call, ok := stmt.(*build.CallExpr)
		if !ok {
			continue
		}

		funcName := buildutil.FuncName(call)
		if funcName == directiveInclude {
			return nil, unsupportedAt(call, UnsupportedInputError{Directive: funcName})
		}
		if err := validateLiteralArguments(call, funcName, registryVersion != "", sourceOverrides); err != nil {
			return nil, err
		}

		switch funcName {
		// Reference: ModuleFileGlobals.module() - lines 152-217
		// See: https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
		case directiveModule:
			// Validation: module() can only be called once
			// Reference: ModuleFileGlobals.java lines 166-168
			if foundModule {
				return nil, fmt.Errorf("the module() directive can only be called once")
			}

			// Validation: module() must be called before any other functions
			// Reference: ModuleFileGlobals.java lines 169-171
			if seenOtherDirective {
				return nil, fmt.Errorf("if module() is called, it must be called before any other functions")
			}

			foundModule = true
			info.Name = buildutil.String(call, attributeName)
			info.RepoName = buildutil.String(call, attributeRepoName)
			if err := validateUserRepoName(info.RepoName); err != nil {
				return nil, err
			}
			info.Version = buildutil.String(call, attributeVersion)
			if registryVersion != "" {
				info.Version = registryVersion
			}
			info.CompatibilityLevel = buildutil.Int(call, attributeCompatibilityLevel)
			if value, present, at, err := integerAttribute(call, attributeCompatibilityLevel); err != nil {
				return nil, unsupportedAt(at, UnsupportedInputError{Directive: funcName, Attribute: attributeCompatibilityLevel})
			} else if present {
				info.CompatibilityLevel = value
			}

			// Parse bazel_compatibility list
			// Reference: ModuleFileGlobals.java lines 65-66, 180-182
			bazelCompat := stringSequenceAttribute(call, attributeBazelCompatibility)
			if len(bazelCompat) > 0 {
				// Validate each bazel_compatibility entry
				for _, entry := range bazelCompat {
					if !bazelCompatibilityPattern.MatchString(entry) {
						return nil, fmt.Errorf("invalid bazel_compatibility value %q: must match pattern (>=|<=|>|<|-)X.Y.Z", entry)
					}
				}
				info.BazelCompatibility = bazelCompat
			}

		// Reference: ModuleFileGlobals.bazelDep() - lines 219-281
		// See: https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
		case directiveBazelDep:
			seenOtherDirective = true
			maximum, maximumSet, at, err := integerAttribute(call, attributeMaxCompatibilityLevel)
			if err != nil {
				return nil, unsupportedAt(at, UnsupportedInputError{Directive: funcName, Attribute: attributeMaxCompatibilityLevel})
			}
			dep := Dependency{
				Name:                     buildutil.String(call, attributeName),
				Version:                  buildutil.String(call, attributeVersion),
				MaxCompatibilityLevel:    maximum,
				MaxCompatibilityLevelSet: maximumSet,
				RepoName:                 buildutil.String(call, attributeRepoName),
				DevDependency:            buildutil.Bool(call, attributeDevDependency),
			}
			if dep.Name == "" {
				return nil, fmt.Errorf("bazel_dep requires name")
			}
			if err := validateUserRepoName(dep.RepoName); err != nil {
				return nil, err
			}
			if buildutil.IsNone(call, attributeRepoName) {
				dep.IsNodepDep = true
				info.NodepDependencies = append(info.NodepDependencies, dep)
				continue
			}
			info.Dependencies = append(info.Dependencies, dep)

		// Reference: ModuleFileGlobals.singleVersionOverride() - lines 476-534
		// See: https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
		case directiveSingleVersion:
			seenOtherDirective = true
			override := Override{
				Type:       "single_version",
				ModuleName: buildutil.String(call, attributeModuleName),
				Version:    buildutil.String(call, attributeVersion),
				Registry:   buildutil.String(call, "registry"),
			}
			if override.ModuleName != "" {
				info.Overrides = append(info.Overrides, override)
			}

		// Bazel parity: parse multiple_version_override directives.
		case directiveMultipleVersion:
			seenOtherDirective = true
			override := Override{
				Type:       "multiple_version",
				ModuleName: buildutil.String(call, attributeModuleName),
				Versions:   stringSequenceAttribute(call, "versions"),
				Registry:   buildutil.String(call, "registry"),
			}
			if override.ModuleName != "" {
				info.Overrides = append(info.Overrides, override)
			}

		// Bazel forwards the other keyword arguments to git_repository:
		// ModuleFileGlobals.gitOverride(), Bazel 9.3.3
		// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java#L1138
		case directiveGit:
			seenOtherDirective = true
			override := Override{
				Type:        "git",
				ModuleName:  buildutil.String(call, attributeModuleName),
				Remote:      buildutil.String(call, "remote"),
				Commit:      buildutil.String(call, "commit"),
				Tag:         buildutil.String(call, "tag"),
				Branch:      buildutil.String(call, "branch"),
				StripPrefix: buildutil.String(call, "strip_prefix"),
			}
			if override.ModuleName != "" {
				info.Overrides = append(info.Overrides, override)
			}

		// Reference: ModuleFileGlobals.localPathOverride() - lines 674-706
		// See: https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java
		case directiveLocalPath:
			seenOtherDirective = true
			override := Override{
				Type:       overrideTypeLocalPath,
				ModuleName: buildutil.String(call, attributeModuleName),
				Path:       buildutil.String(call, "path"),
			}
			if override.ModuleName != "" {
				info.Overrides = append(info.Overrides, override)
			}

		// Bazel forwards the other keyword arguments to http_archive:
		// ModuleFileGlobals.archiveOverride(), Bazel 9.3.3
		// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java#L1093
		case directiveArchive:
			seenOtherDirective = true
			override := Override{
				Type:        "archive",
				ModuleName:  buildutil.String(call, attributeModuleName),
				Integrity:   cmp.Or(buildutil.String(call, "integrity"), sha256Integrity(buildutil.String(call, "sha256"))),
				StripPrefix: buildutil.String(call, "strip_prefix"),
			}
			if url := buildutil.String(call, "url"); url != "" {
				override.URLs = append(override.URLs, url)
			}
			if sourceOverrides == sourceOverrideLegacyURLs {
				if url := buildutil.String(call, "urls"); url != "" {
					override.URLs = append(override.URLs, url)
				}
			}
			override.URLs = append(override.URLs, stringSequenceAttribute(call, "urls")...)
			if override.ModuleName != "" {
				info.Overrides = append(info.Overrides, override)
			}

		default:
			// Other function calls (use_repo_rule, use_extension, etc.) also count
			// as "other directives" for the module() ordering check
			seenOtherDirective = true
		}
	}

	if requireModule && !foundModule {
		return nil, fmt.Errorf("no module() declaration found")
	}

	return info, nil
}

// integerAttribute reads an integer keyword argument. When it is present but
// not a literal integer, err is set and at is the expression to blame.
func integerAttribute(call *build.CallExpr, name string) (value int, present bool, at build.Expr, err error) {
	for _, arg := range call.List {
		assign, ok := arg.(*build.AssignExpr)
		if !ok {
			continue
		}
		key, ok := assign.LHS.(*build.Ident)
		if !ok || key.Name != name {
			continue
		}
		literal, ok := assign.RHS.(*build.LiteralExpr)
		if ok {
			value, err = parseIntegerToken(literal.Token)
			return value, true, assign.RHS, err
		}
		if unary, ok := assign.RHS.(*build.UnaryExpr); ok && unary.Op == "-" {
			if literal, ok := unary.X.(*build.LiteralExpr); ok {
				value, err = parseIntegerToken("-" + literal.Token)
				return value, true, assign.RHS, err
			}
		}
		return 0, true, assign.RHS, fmt.Errorf("nonliteral integer attribute %s", name)
	}
	return 0, false, nil, nil
}

// ModuleFileGlobals has the same explicit module() parameter set in Bazel
// 6.6.0, 7.0.0, 7.6.0, 8.0.0, 8.6.0, 9.0.0 and 9.4.0.
func validateModuleCallKeywords(call *build.CallExpr) error {
	for _, arg := range call.List {
		assign, ok := arg.(*build.AssignExpr)
		if !ok || assign.Op != "=" {
			continue
		}
		name, ok := assign.LHS.(*build.Ident)
		if !ok {
			continue
		}
		switch name.Name {
		case attributeName, attributeVersion, attributeCompatibilityLevel, attributeRepoName, attributeBazelCompatibility:
		default:
			return &BadModuleError{Message: fmt.Sprintf("module() got unexpected keyword argument %q", name.Name)}
		}
	}
	return nil
}

// validateLiteralArguments rejects computed coordinates instead of turning
// them into empty strings and silently changing the dependency graph.
func validateLiteralArguments(call *build.CallExpr, directive string, registryVersionKnown bool, sourceOverrides sourceOverridePolicy) error {
	var stringsOnly, listsOnly []string
	switch directive {
	case directiveModule:
		if err := validateModuleCallKeywords(call); err != nil {
			return err
		}
		stringsOnly = []string{attributeName, attributeVersion, attributeRepoName}
		listsOnly = []string{attributeBazelCompatibility}
	case directiveBazelDep:
		stringsOnly = []string{attributeName, attributeVersion, attributeRepoName}
	case directiveSingleVersion:
		stringsOnly = []string{attributeModuleName, attributeVersion, "registry"}
	case directiveMultipleVersion:
		stringsOnly = []string{attributeModuleName, "registry"}
		listsOnly = []string{"versions"}
	case directiveLocalPath:
		stringsOnly = []string{attributeModuleName, "path"}
	case directiveGit:
		stringsOnly = []string{attributeModuleName}
		if sourceOverrides != sourceOverrideInactive {
			stringsOnly = append(stringsOnly, "remote", "commit", "tag", "branch", "strip_prefix")
		}
	case directiveArchive:
		stringsOnly = []string{attributeModuleName}
		if sourceOverrides != sourceOverrideInactive {
			stringsOnly = append(stringsOnly, "url", "integrity", "sha256", "strip_prefix")
			listsOnly = []string{"urls"}
		}
	default:
		return nil
	}
	seen := make(map[string]bool)
	for _, arg := range call.List {
		assign, ok := arg.(*build.AssignExpr)
		if !ok || assign.Op != "=" {
			return unsupportedAt(arg, UnsupportedInputError{Directive: directive, Reason: "only explicit keyword arguments are supported"})
		}
		name, ok := assign.LHS.(*build.Ident)
		if !ok || seen[name.Name] {
			return unsupportedAt(arg, UnsupportedInputError{Directive: directive, Reason: "keyword arguments must be unique identifiers"})
		}
		seen[name.Name] = true
		if directive == directiveBazelDep && name.Name == attributeDevDependency {
			boolean, ok := assign.RHS.(*build.Ident)
			if !ok || (boolean.Name != literalTrue && boolean.Name != literalFalse) {
				return unsupportedAt(assign.RHS, UnsupportedInputError{Directive: directive, Attribute: name.Name})
			}
		}
		if directive == directiveModule && name.Name == attributeVersion && registryVersionKnown {
			continue
		}
		if slices.Contains(stringsOnly, name.Name) {
			if directive == directiveBazelDep && name.Name == attributeRepoName && buildutil.IsNone(call, attributeRepoName) {
				continue
			}
			if _, ok := assign.RHS.(*build.StringExpr); !ok {
				return unsupportedAt(assign.RHS, UnsupportedInputError{Directive: directive, Attribute: name.Name})
			}
		}
		if slices.Contains(listsOnly, name.Name) {
			values, ok := stringSequenceElements(assign.RHS)
			if !ok {
				// A scalar string is a definite type error for an active
				// archive override. A computed sequence may require evaluation.
				if directive == directiveArchive {
					if _, scalar := assign.RHS.(*build.StringExpr); scalar {
						if sourceOverrides == sourceOverrideLegacyURLs {
							continue
						}
						return &BadModuleError{Message: "archive_override() urls must be a sequence of strings"}
					}
				}
				return unsupportedAt(assign.RHS, UnsupportedInputError{Directive: directive, Attribute: name.Name})
			}
			for _, value := range values {
				if _, ok := value.(*build.StringExpr); !ok {
					return unsupportedAt(assign.RHS, UnsupportedInputError{Directive: directive, Attribute: name.Name})
				}
			}
		}
	}
	return nil
}

// Bazel sequence arguments accept list and tuple literals. The same shape
// check serves extraction and validation, including normalized evaluator output.
func stringSequenceElements(expr build.Expr) ([]build.Expr, bool) {
	switch seq := expr.(type) {
	case *build.ListExpr:
		return seq.List, true
	case *build.TupleExpr:
		return seq.List, true
	default:
		return nil, false
	}
}

func stringSequenceAttribute(call *build.CallExpr, name string) []string {
	for _, arg := range call.List {
		assign, ok := arg.(*build.AssignExpr)
		if !ok {
			continue
		}
		key, ok := assign.LHS.(*build.Ident)
		if !ok || key.Name != name {
			continue
		}
		// Inactive archive overrides can contain arbitrary forwarded
		// repository-rule attributes. Preserve only inspectable string values.
		values, ok := stringSequenceElements(assign.RHS)
		if !ok {
			return nil
		}
		result := make([]string, 0, len(values))
		for _, value := range values {
			if literal, ok := value.(*build.StringExpr); ok {
				result = append(result, literal.Value)
			}
		}
		return result
	}
	return nil
}

// The latest Bazel releases accept these user-provided repository names.
// Older releases required an alphabetic initial character; the resolver
// enforces that additional version-specific restriction.
var userRepoNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func validateUserRepoName(name string) error {
	if name != "" && !userRepoNamePattern.MatchString(name) {
		return &BadModuleError{Message: fmt.Sprintf("invalid user-provided repo name %q", name)}
	}
	return nil
}

// Only direct top-level selection calls can be evaluated statically. Looking
// through the entire AST prevents assignments and nested calls from silently
// hiding dependencies or includes from the extractor.
func validateDirectivePlacement(f *build.File) error {
	topLevel := make(map[*build.CallExpr]bool)
	for _, stmt := range f.Stmt {
		if call, ok := stmt.(*build.CallExpr); ok {
			topLevel[call] = true
		}
	}
	var invalid error
	build.Walk(f, func(expr build.Expr, stack []build.Expr) {
		ident, ok := expr.(*build.Ident)
		if !ok || invalid != nil {
			return
		}
		switch ident.Name {
		case directiveModule, directiveBazelDep, directiveSingleVersion, directiveMultipleVersion, directiveLocalPath, directiveGit, directiveArchive, directiveInclude:
			// Keyword names are not references to builtin values.
			if len(stack) >= 2 {
				if assign, ok := stack[len(stack)-1].(*build.AssignExpr); ok && assign.LHS == ident {
					if _, keyword := stack[len(stack)-2].(*build.CallExpr); keyword {
						return
					}
				}
			}
			// Selecting builtins may only occur as the callee of a direct
			// top-level call. Aliasing or rebinding them requires evaluation.
			if len(stack) > 0 {
				if call, ok := stack[len(stack)-1].(*build.CallExpr); ok && call.X == ident && topLevel[call] {
					return
				}
			}
			invalid = unsupportedAt(ident, UnsupportedInputError{Directive: ident.Name, Reason: "must be a direct top-level call; aliases and rebinding are unsupported"})
		}
	})
	return invalid
}

func parseIntegerToken(token string) (int, error) {
	value, err := strconv.ParseInt(token, 0, 32)
	return int(value), err
}

// sha256Integrity converts an http_archive sha256 attribute (hex) to the
// Subresource Integrity form of its integrity attribute, or "" if invalid.
func sha256Integrity(hexDigest string) string {
	digest, err := hex.DecodeString(hexDigest)
	if err != nil || len(digest) != sha256.Size {
		return ""
	}
	return "sha256-" + base64.StdEncoding.EncodeToString(digest)
}

// unsupportedAt completes u with where in the input the expression starts.
func unsupportedAt(at build.Expr, u UnsupportedInputError) *UnsupportedInputError {
	if at != nil {
		start, _ := at.Span()
		u.Line, u.Column = start.Line, start.LineRune
		u.at = at
	}
	return &u
}
