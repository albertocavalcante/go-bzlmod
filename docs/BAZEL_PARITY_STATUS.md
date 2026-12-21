# Validation evidence and known parity gaps

Updated during the 2026-12-21 parity work. This records specific validation evidence for the
static module resolver. See [tracking issue #2](https://github.com/albertocavalcante/go-bzlmod/issues/2).

## Reproduced evidence

| Check                                                | Result and scope                                                                                      |
| ---------------------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| Saved release matrix                                 | 222 of 222 visible-module sets and comparable displayed direct-edge sets match                        |
| Complete local BCR snapshot (historical, 2026-10-24) | 954 resolutions, 25 asserted unsupported inputs, 0 unexpected failures, 11 documented workspace skips |
| First-success strategy benchmark (historical)        | 14 binary choices: 33,742,991 B/op eager versus 68,181 B/op lazy on Apple M4, Go 1.27.1, GOMAXPROCS=4 |

The saved release matrix covers two fixtures, three visibility modes and 37 Bazel releases. Its
offline fixture includes 190 real `MODULE.bazel` files from BCR revision
`4358b0114b93a2abac2c1cbb53f0be27dd126fde` (2026-12-21), including newer tool versions missing
from the older snapshot. Every file is checked against its manifest SHA-256. See
[fixture provenance and regeneration](../e2e/testdata/release_matrix_registry.README.md).
The native Bazel JSON goldens were retained. No result was generated from library output.

For cycle-enabled saved output, direct edges are compared exactly. Earlier Bazel output omitted
ancestor back edges and the outgoing edges of some displayed unused leaves. The comparison requires
every displayed direct edge and permits only these reference-backed omissions. 106 historical cases
had 1,599 ancestor-cycle edge exclusions and 33 unused-leaf outgoing edge exclusions. No selected
module or unexpected displayed edge is ignored. Native Bazel 9.0.0 and 9.4.0 comparisons of
the explicit `rules_java` conflict fixture passed exact visible module and direct-edge sets at the
pinned BCR revision in default mode. Bazel 9.4.0 also passed the same fixture in `include_builtin`
mode. The comparisons used `--cycles`, batch execution and a bounded JVM.

The computed-declaration differential fixture requests `bazel_skylib` using a computed version.
With the opt-in evaluator, exact visible module and direct-edge sets matched native Bazel 7.0.0,
8.6.0 and 9.4.0 against the pinned BCR revision. The first two Go runs used the byte-verified
registry archive. Bazel 9.4.0 required an additional `apple_support` coordinate outside that
archive, and passed with both Go and Bazel using the full pinned registry. The native CI matrix
checks all three releases against the full registry.

Exact `MODULE.tools` configurations were verified against the tagged upstream source for 14 more
stable releases through Bazel 9.4.0, bringing the configuration table to 51 tags. The 37-version saved
matrix stays fixed to releases with native goldens. Select a newer version explicitly in live mode.

The separate full-corpus snapshot is pinned to `ab4017a7417cbd1e7eba34cb55aba99aa2be9808`
(2026-02-19), with 990 module directories. The corpus resolves each module's latest non-yanked
version from a clean, fully materialized local checkout. Unsupported classifications assert exact
directive, attribute and transitive origin. Sparse or dirty checkouts and missing deterministic
fixtures fail. The unsupported cases and workspace skips are exclusions from the historical run.

## Reproduce

Run root checks with `just check`. That compiles the independent E2E harness in short mode.
For native Bazel and full corpus commands see the [README](../README.md#develop-and-validate).

From `e2e/`, run the offline saved-matrix suite, also checked in hosted CI:

```sh
GO_BZLMOD_E2E_RELEASE_MATRIX=1 \
go test -race -count=1 -timeout=10m -run '^TestE2E_BazelReleaseMatrix_VisibleGraphParity$' ./...
```

Set `GO_BZLMOD_E2E_RELEASE_MATRIX_REGISTRY=file:///path/to/bazel-central-registry` to use an explicit
registry instead. A missing coordinate or library error fails the case. An explicit request combined
with short mode fails. Use the `FIXTURE`, `MODE` and `VERSION` filters prefixed with
`GO_BZLMOD_E2E_RELEASE_MATRIX_` to narrow an investigation.

`GO_BZLMOD_E2E_RELEASE_MATRIX_LIVE=1` runs native Bazel for the selected versions instead of reading
goldens. It requires Bazel/Bazelisk and uses the full registry at the pinned revision unless overridden.
`..._REFRESH=1` additionally writes new goldens. Refresh only after inspecting native output, registry
context and the resulting diff.

For the memory measurement:

```sh
GOMAXPROCS=4 go test -run '^$' -bench BenchmarkSelectionFirstSuccess -benchmem ./selection
```

The benchmark fixes an early-success workload. Lazy enumeration removes exponential retained
strategy state; unsuccessful searches can still require exponential CPU. Use `RunContext` or a
bounded resolution context for cancellation. Reproduce the eager comparison by applying the same
benchmark to the parent implementation, limiting it to 8 and 14 choices.

## Remaining work

1. Extend native repository-mapping comparisons and matrix coverage to additional fixtures and the
   newer tool configurations. Selected apparent repository aliases are represented on graph nodes
   and covered by focused version-selection regressions. The saved graphs cover two workspaces;
   a complete native release-matrix refresh and full BCR corpus run are separate validation tasks.
2. Extend source acquisition and computed-declaration coverage behind explicit IO boundaries
   ([#43](https://github.com/albertocavalcante/go-bzlmod/issues/43)). `WithModuleEvaluator` adds an
   optional fallback for unsupported static selecting inputs. The separate E2E module exercises
   the bounded `starlark-go-bazel/modulefile` callback across computed root includes and transitive
   registry declarations, including provenance and static graph equivalence. The native test
   compares computed root declarations against Bazel 7.0.0, 8.6.0 and 9.4.0 when explicitly enabled.
   Source acquisition for archive and git overrides and extension-generated repositories remain
   outside this resolution graph.
3. Automatic vendor and lockfile resolution modes remain reserved. A future lockfile integration
   must verify bytes before they drive transitive requests, preserve existing extension/unknown
   data, and commit updates atomically after all target checks succeed. Current non-default options
   fail explicitly before resolution IO.
4. Standalone lockfile serialization preserves its modeled schemas, not arbitrary unknown fields;
   allowed-yank bookkeeping and atomic replacement need dedicated validation before automatic use.

The historical extraction and parity plans are retained for context; their old package maps,
coverage counts and multiple-resolver descriptions are not current contracts. Exact PR review SHAs,
findings and hosted check state belong in each PR. A failed/unavailable CI check blocks merging;
native test evidence cannot substitute for an enabled SonarCloud analysis. SonarCloud is currently
paused while the subscription is inactive; its CI job reports that status explicitly.
