# go-bzlmod

[![Go Reference](https://pkg.go.dev/badge/github.com/albertocavalcante/go-bzlmod.svg)](https://pkg.go.dev/github.com/albertocavalcante/go-bzlmod)
[![CI](https://github.com/albertocavalcante/go-bzlmod/actions/workflows/ci.yml/badge.svg)](https://github.com/albertocavalcante/go-bzlmod/actions/workflows/ci.yml)

Inspect `MODULE.bazel` files, resolve Bazel module dependencies and query the resulting graph from Go.
Use it in dependency analysis tools, registry clients, version comparison and automated policy checks
without starting Bazel.

| Task                                                   | API                                               |
| ------------------------------------------------------ | ------------------------------------------------- |
| Extract declared dependencies from a module file       | `ParseModuleFile`, `ParseRootModuleContent`       |
| Resolve transitive dependencies and overrides          | `Resolve` with a file, content or registry source |
| Find dependency paths, dependents or export a graph    | `result.Graph`                                    |
| Compare two resolutions                                | `DiffResolutions`                                 |
| Capture accessed registry files in a lockfile snapshot | `WithRegistryTrace`, `result.ToLockfile`          |

The resolver uses static parsing by default and supports an opt-in evaluation hook for computed
module declarations. Module extensions, source archive fetching and Bazel builds remain outside
its scope. See [validation and known gaps](docs/BAZEL_PARITY_STATUS.md) for the current parity status.

## Install

Requires **Go 1.26.0 or newer**. Bazel is unnecessary for library use.

```sh
go get github.com/albertocavalcante/go-bzlmod@latest
```

The runtime module depends on
[`go-bzlmod-ast`](https://github.com/albertocavalcante/go-bzlmod-ast), pinned in `go.mod`.
No sibling checkout or local `replace` is required. Development tools and E2E dependencies live in
separate modules and are not runtime dependencies. For unreleased changes on the default branch,
use `@main` instead of `@latest`.

## Quick start

### Resolve a module file

```go
package main

import (
    "context"
    "fmt"
    "log"
    "time"

    gobzlmod "github.com/albertocavalcante/go-bzlmod"
    "github.com/albertocavalcante/go-bzlmod/graph"
)

func main() {
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()

    result, err := gobzlmod.Resolve(ctx, gobzlmod.FileSource("MODULE.bazel"),
        gobzlmod.WithYankedCheck(true),
        gobzlmod.WithYankedBehavior(gobzlmod.YankedVersionError),
    )
    if err != nil {
        log.Fatal(err)
    }
    for _, module := range result.Modules {
        fmt.Printf("%s@%s (depth %d)\n", module.Name, module.Version, module.Depth)
    }

    // Show one shortest path from the root to rules_go, when present.
    if module := result.Module("rules_go"); module != nil {
        key := graph.ModuleKey{Name: module.Name, Version: module.Version}
        fmt.Println(result.Graph.Path(result.Graph.Root, key))
    }
}
```

### Choose an input source

All three input types use the same `Resolve` API.

| Source                                                | Result                                                                                                |
| ----------------------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| `FileSource("MODULE.bazel")`                          | Dependencies of the file's root module; local override paths are relative to that file                |
| `ContentSource(content)`                              | Dependencies of the supplied root; local override paths are relative to the process working directory |
| `RegistrySource{Name: "rules_go", Version: "0.50.0"}` | The requested module at depth 0, plus its dependencies                                                |

`Modules` is sorted by name. Use `result.Module("rules_go")` to find a module rather than assuming
an array position. Multiple-version and unused-module views can contain several versions of one
name; use the graph's module keys for version-specific queries. `WithIncludeUnusedModules(true)`
follows reachable original and selected dependency edges, like `bazel mod graph --include_unused`.
An original coordinate replaced before discovery is visible with `DependenciesUnknown` set.
Each graph node's `RepositoryAliases` maps declared apparent repository names to selected module
coordinates.

For most graph operations, prefer exact `graph.ModuleKey` values. `Path` finds one shortest path,
`ShortestPaths` and `AllPathsLimit` cap path enumeration with a positive limit, and `ToJSON` and `ToDOT` export the graph.
See the [graph API](docs/graph-api.md) for other traversal methods and their cost.

### Parse declarations without registry IO

```go
info, err := gobzlmod.ParseRootModuleContent(`
VERSION = "1.7.1"
module(name = "example", version = "1.0.0")
bazel_dep(name = "bazel_skylib", version = VERSION)
`)
if err != nil {
    log.Fatal(err)
}
fmt.Println(info.Dependencies[0].Name, info.Dependencies[0].Version)
// bazel_skylib 1.7.1
```

Choose an extractor based on the input.

| Function                                   | Input                                                                                 |
| ------------------------------------------ | ------------------------------------------------------------------------------------- |
| `ParseRootModuleContent`                   | Root content, including empty files or roots that omit `module()`                     |
| `ParseModuleFile`, `ParseModuleContent`    | A module file or content that declares `module()`                                     |
| `ParseRegistryModuleContent`               | Registry module content with an authoritative version from its coordinate             |
| `ResolvedSyntax`, `ResolvedRegistrySyntax` | Syntax tree with supported top-level constant bindings applied to directive arguments |

`FileSource` and `ContentSource` also accept empty roots and roots without `module()`.
A `local_path_override` target requires `module()`.

#### Static expressions

The parser extracts declarations and resolves earlier, single top-level bindings to literal values
such as strings, integers, `True`, `False` and `None`. It also supports string concatenation and
limited literal `.format(...)` and `%` expressions, with strings capped at 4 KiB. Explicit list
literals and tuple sequences in calls are supported. Mutable list bindings and unsupported computed selecting inputs,
such as loops that declare dependencies, produce `UnsupportedInputError` with source positions and
included-file context when applicable. Registry parsing skips comprehensions that declare only dev
dependencies and overrides. During discovery, transitive dev dependencies and overrides do not
participate in selection. Forwarded git and archive metadata in inactive overrides is extracted
when it has a supported literal shape. Root overrides validate the metadata they consume, and
explicit Bazel 6.6 or 7.x emulation accepts the historical literal scalar `archive_override(urls=...)`
form. The opt-in evaluator also supports computed scalar URLs under Bazel 7.x emulation.
Explicit unknown `module()` keywords are rejected as invalid.

The static parser limits each module file to 4 MiB, delimiter nesting to 16,384 levels and
operators per expression to 32,768. A file can contain up to 100,000 logical statement or
standalone comment lines and 500,000 lexical tokens. These conservative bounds protect the static parser before processing
untrusted inputs. Included files have their own smaller byte and expansion limits.

The syntax APIs expose resolved arguments of top-level statements (including extension and toolchain
declarations) to downstream syntax readers. Remaining computed expressions are left in the tree.
Low-level AST and label packages live in [go-bzlmod-ast](https://github.com/albertocavalcante/go-bzlmod-ast).

#### Opt-in computed declarations

Supply a `ModuleEvaluator` implementation with `WithModuleEvaluator` to resolve inputs the static
parser reports as `UnsupportedInputError`. The same hook is used for roots, registry modules,
registry overrides and local path overrides. Static parsing succeeds without invoking the hook for
literal files, and ordinary syntax and validation errors still propagate directly.

The optional [`starlark-go-bazel/modulefile`](https://github.com/albertocavalcante/starlark-go-bazel/tree/main/modulefile)
package provides a bounded implementation. Add that package to your application's own Go module:

```sh
go get github.com/albertocavalcante/starlark-go-bazel@v0.1.1-0.20261221224733-c897fca6df49
```

```go
import "github.com/albertocavalcante/starlark-go-bazel/modulefile"

// Pass modulefile.EvaluateModule directly as the hook.
result, err := gobzlmod.Resolve(ctx, gobzlmod.FileSource("MODULE.bazel"),
    gobzlmod.WithModuleEvaluator(modulefile.EvaluateModule),
)
```

An evaluator receives the source, Bazel version and module role. It reports literal selecting
calls with their original source positions. A filesystem include reader, when available, is confined
to the module directory. The implementation is responsible for executing and validating Starlark,
including non-selecting calls, respecting cancellation, enforcing execution limits and handling
concurrent requests. The resolver validates emitted declarations before selection. External registry
caches retain the original module bytes, so subsequent resolutions apply their own evaluator options.

`ParseRootModuleContentWithEvaluator` and `ParseModuleFileWithEvaluator` expose the evaluated
module directly. `ModuleInfo.Evaluated`, `ResolutionList.RootEvaluated` and
`ModuleToResolve.Evaluated` identify fallback use. Each emitted dependency is conservatively marked
`Computed` with its call-site `Position`. A dependency editor can use this provenance to avoid rewriting
a computed version.

## Resolution behavior

```mermaid
flowchart LR
    A[File, content or registry source] --> B[Discover requirements]
    R[(Registry and local modules)] --> B
    B --> C[Select versions and apply overrides]
    C --> D[Prune and assemble dependency graph]
```

Discovery reads required `MODULE.bazel` files, including eligible nodep constraints. A nodep requirement
participates once its module name is reachable through an ordinary dependency. Missing required dependencies
fail resolution. Selection chooses the highest requested version within each selection group and tries
ambiguous compatibility choices lazily in deterministic order, honoring context cancellation.

| Capability                                                          | Support                                                                                                       |
| ------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| Literal top-level `module` and `bazel_dep`                          | Supported, including explicit zero compatibility constraints                                                  |
| Root `single_version_override` / `multiple_version_override`        | Version selection and registry overrides                                                                      |
| Root `local_path_override`                                          | Reads the local target's real dependencies; FileSource resolves relative paths beside the root file           |
| Used `git_override` / `archive_override`                            | `errors.ErrUnsupported`; `WithUnfetchedSourceOverrides` keeps them with unknown deps                          |
| `include` in FileSource and `local_path_override` targets           | Followed as Bazel does: main-repository labels, no cycles, no `module()` in an included file                  |
| `include` in a registry module                                      | `dev_dependency` includes ignored, as in Bazel; any other include is a `BadModuleError`                       |
| `include` in `ContentSource`, computed selecting arguments, aliases | Static `errors.ErrUnsupported` with line and column; optional `WithModuleEvaluator` for computed declarations |
| Module extension and toolchain declarations                         | Not evaluated; their generated repositories are outside the resolved graph                                    |
| Bazel version emulation                                             | Optional `WithBazelVersion`; uses the checked-in `MODULE.tools` table, with custom lookup/transform hooks     |
| Compatibility levels                                                | Legacy behavior without a Bazel version; ignored for the 8.6 branch and 9.1+, retained in the 9.0 branch      |
| Graph queries                                                       | `result.Graph`, with module keys, paths, reverse dependencies and explanations                                |

The extractor permits unrelated extension declarations and ignores unknown calls. It can accept a file
that Bazel rejects (for example, a misspelled `module()` in a root). Unsupported static selecting inputs
expose `UnsupportedInputError`. Use `errors.Is(err, errors.ErrUnsupported)` to classify them.
Patches and source-rule evaluation are outside the supported resolution scope. Error messages show registry URLs without
their userinfo, query or fragment, which can hold credentials or tokens; `RegistryError.URL`
keeps the URL as requested.

## Configure registries and policy

```go
result, err := gobzlmod.Resolve(ctx, src,
    gobzlmod.WithRegistries("https://private.example.com", gobzlmod.DefaultRegistry),
    gobzlmod.WithDevDeps(),
    gobzlmod.WithDirectDepsMode(gobzlmod.DirectDepsError),
)
```

Registries are tried in priority order. **Only a 404 permits initial fallback.** Once a registry
provides `name@version`, that coordinate's source and metadata stay with that origin; other versions
may come from other registries. Authentication, server, TLS and timeout failures are returned.
For a local registry layout, use `WithRegistries("file:///absolute/path/to/registry")`.
Local registry reads are confined to that directory, including symlink handling.

Defaults exclude root dev dependencies, omit implicit Bazel tools unless a Bazel version is set,
and leave yank/deprecation checks off. Transitive dev dependencies are always excluded.
`DefaultOptions()` is an optional bundle enabling yank warnings, deprecation warnings and a
15-second request timeout; these are library defaults, not an exact copy of Bazel defaults.
Yank metadata fetch failures follow Bazel's fail-open behavior. A missing or blank `metadata.json`
yanks nothing. An unreadable file, malformed yank coordinate, or duplicate normalized coordinate
leaves that module unchecked, with `ModuleToResolve.MetadataError` set and a warning in `Warnings`.
For strict policy, check `MetadataError`. Configure allowed yanked versions with
`WithAllowedYankedVersions`, including comma-separated entries and build-metadata aliases.
Yank, compatibility and source checks apply to selected modules, including selected hidden builtin
dependencies, regardless of graph visibility.

Direct-dependency checks compare effective root edges after overrides against selection results.
`DirectDepsWarn` adds warnings; `DirectDepsError` returns `DirectDepsMismatchError`.
Progress callbacks receive balanced resolution and attempted-module-fetch start/end events,
including failures. They must be thread-safe and return quickly.

These reserved options accept only the values below. Other values return an error **before resolution IO**.

| Option                 | Accepted value                                                          |
| ---------------------- | ----------------------------------------------------------------------- |
| `WithVendorDir`        | Empty only; use a `file://` registry for the registry layout            |
| `WithLockfileMode`     | `LockfileOff` only                                                      |
| `WithLockfilePath`     | Empty only                                                              |
| `WithSubstituteYanked` | `false` only; selected yanked versions are never automatically replaced |

See the [full option reference](docs/resolution-options.md) for custom HTTP clients, external caches,
Bazel hooks and warning policies. Shared external caches are automatically namespaced by registry;
old unqualified entries become misses. For manual prepopulation, use `ScopeModuleCache`.

## Registry traces and lockfiles

`WithRegistryTrace()` records raw SHA-256 hashes for accessed registry `MODULE.bazel`, `source.json`
and optional `bazel_registry.json` files, and hydrates each registry-backed module's `Source`.
Missing probed files have nil hashes. It fetches metadata, not the module's source archive.

`result.ToLockfile()` creates a new snapshot. The [lockfile package](lockfile/) provides explicit
parsing, comparison and serialization. Neither path implements Bazel's automatic lockfile modes,
module-extension evaluation, or an update preserving all unknown fields of an existing lockfile.
Local override and file-registry content is outside the portable HTTP registry hash trace.
Do not treat a newly generated snapshot as a verified replacement for an existing Bazel lockfile.

## Develop and validate

```sh
just check
# Equivalent without Just:
bash scripts/check.sh all
```

This checks formatting, module tidiness and the runtime dependency graph, builds/vets, runs the root
race suite, pinned linters and staticcheck, and compiles the separate E2E harness in short mode.
**Short mode skips live Bazel and corpus tests.** Run those explicitly:

```sh
# Native Bazel 7.0.0 E2E comparison (verified installer pins version + SHA-256):
bash scripts/install-bazel.sh /tmp/go-bzlmod-bazel
GO_BZLMOD_E2E_BAZEL=/tmp/go-bzlmod-bazel/bazel bash scripts/check.sh e2e-live

# Saved Bazel release matrix against the checked-in, hash-verified registry fixture:
(cd e2e && GO_BZLMOD_E2E_RELEASE_MATRIX=1 go test -race -count=1 -timeout=10m -run '^TestE2E_BazelReleaseMatrix_VisibleGraphParity$' ./...)

# Computed-declaration native parity (Bazel 7.0.0, 8.6.0 and 9.4.0):
(cd e2e && GO_BZLMOD_E2E_EVALUATOR_LIVE=1 go test -count=1 -timeout=12m -run '^TestE2E_ModuleEvaluatorNativeParity$' .)

# Complete pinned local BCR corpus; see e2e/bcr_corpus_test.go for its revision:
cd e2e
GO_BZLMOD_E2E_BCR_CORPUS=1 \
GO_BZLMOD_E2E_BCR_PATH=/path/to/bazel-central-registry \
go test -race -count=1 -timeout=5m -run TestE2E_BCRCorpus ./...
```

The saved release matrix covers 222 cases across 37 Bazel releases, with checked-in registry inputs
and native graph goldens. Exact tool dependencies are configured for stable releases through
Bazel 9.4.0.

The [recorded validation of the pinned 990-module snapshot](docs/BAZEL_PARITY_STATUS.md) yielded
**954 resolutions, 25 asserted unsupported inputs, 0 unexpected failures and 11 documented monorepo
skips**. It measured static resolution against that snapshot. The harness rejects dirty, wrong-revision
or incomplete sparse checkouts.
[Parity evidence](docs/BAZEL_PARITY_STATUS.md) records the saved release-matrix results, fixture
provenance and remaining validation limits. [CONTRIBUTING.md](CONTRIBUTING.md) documents the review workflow.

## Benchmarks

Run the deterministic scaling benchmarks without live registry requests or Bazel:

```sh
GOMAXPROCS=4 go test -run '^$' \
  -bench 'Benchmark(ParseModuleScaling|ResolvedSyntaxNesting|ResolveSharedVersions|SelectionLayered|SelectionFirstSuccess|GraphBoundedPaths|LockfileRegistryHashes)$' \
  -benchmem -benchtime=200ms -count=5 ./...

# Compare static parsing, opt-in overhead and bounded computed declarations:
(cd e2e && GOMAXPROCS=4 go test -run '^$' -bench '^BenchmarkModuleEvaluatorParsing$' -benchmem -benchtime=200ms -count=5 .)
```

| Workload                 | Scale                                                            | Measures                                                |
| ------------------------ | ---------------------------------------------------------------- | ------------------------------------------------------- |
| `ParseModuleScaling`     | 16, 128, 512 dependencies, with literals or constants            | Time, allocations, bytes/s                              |
| `ResolvedSyntaxNesting`  | 128, 1024, 4096 nested format expressions                        | Full syntax parsing and constant folding cost           |
| `ResolveSharedVersions`  | 25, 97, 385 selected modules with conflicting requested versions | Full resolution cost, transport requests/op, modules/op |
| `SelectionLayered`       | 67, 259, 1027 candidates in layered graphs                       | Pure selection cost and candidates/op                   |
| `SelectionFirstSuccess`  | 8, 14, 64 binary compatibility choices                           | Lazy strategy search with early success                 |
| `GraphBoundedPaths`      | Up to 128 shared dependency diamonds, limit 16 paths             | Bounded path enumeration cost and paths/op              |
| `LockfileRegistryHashes` | 128, 1024, 4096 hashes                                           | JSON parse and serialization cost                       |

The resolver workload uses a fixed in-memory HTTP transport to isolate discovery, parsing, selection
and result assembly from network latency. Cold runs fetch all candidate module files; warm runs reuse
an external byte cache and assert zero transport requests. The graph benchmark bounds `AllPathsLimit`
to 32 diamonds and scales `ShortestPaths` to 128; each layer doubles the number of possible paths.
Fixtures are built before timing and outputs are checked for correctness.

For comparisons, save repeated benchmark output to `before.txt` and `after.txt` on the same machine,
Go toolchain and `GOMAXPROCS` setting. Use `benchstat before.txt after.txt` (from
[golang.org/x/perf](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat)) to compare the samples.
`just bench` runs every benchmark, including the smaller loopback HTTP workloads.

## Packages and license

See [package boundaries](docs/packages.md), [graph queries](docs/graph-api.md), and
[Bazel compatibility checks](docs/bazel-compatibility.md).

Dual licensed under [MIT](LICENSE-MIT) or [Apache-2.0](LICENSE-APACHE), at your option.
