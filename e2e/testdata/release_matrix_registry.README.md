# Pinned registry snapshot for the release matrix

The saved release matrix uses 190 real `MODULE.bazel` files from
[bazelbuild/bazel-central-registry at 4358b011](https://github.com/bazelbuild/bazel-central-registry/tree/4358b0114b93a2abac2c1cbb53f0be27dd126fde)
(retrieved December 21, 2026). The original files, including copyright and license
notices, are preserved in the ZIP. The upstream Apache 2.0 license is
[redistributed alongside it](release_matrix_registry.LICENSE).

The snapshot contains the 189 distinct registry module coordinates in the
saved Bazel JSON graphs, plus `zlib@1.2.12`, which is requested during
discovery and pruned from the visible graph. All 190 coordinates exist in
this BCR commit, including the newer tool modules absent from the
February corpus snapshot. The complete BCR corpus fixture remains separate. This snapshot covers the two release-matrix workspaces and their
discovery requirements.

| File                                                                           | Purpose                                                      |
| ------------------------------------------------------------------------------ | ------------------------------------------------------------ |
| [release_matrix_registry_manifest.json](release_matrix_registry_manifest.json) | Immutable upstream revision and SHA-256 of every source file |
| [release_matrix_registry.zip](release_matrix_registry.zip)                     | Compact offline fixture with the exact source bytes          |
| [release_matrix_registry.LICENSE](release_matrix_registry.LICENSE)             | Upstream BCR Apache 2.0 license                              |

The test rejects unknown or duplicate paths, missing files, incorrect hashes,
invalid coordinates and oversized or nonregular archive members. The saved
matrix unpacks the verified bundle into a temporary local registry. This
requires neither network access nor Bazel installation. The live matrix
uses the full registry at the same immutable upstream revision, unless
an explicit registry URL is supplied.

Run from `e2e/`:

```sh
GO_BZLMOD_E2E_RELEASE_MATRIX=1 go test -count=1 -timeout=10m \
  -run '^TestE2E_BazelReleaseMatrix_VisibleGraphParity$' .
```

The 222 saved Bazel output files cover 37 historical releases, two fixtures
and three visibility modes. They come from previous native Bazel runs and
were preserved for this registry update. Adding a supported MODULE.tools
configuration does not change the saved matrix. To compare a newly
configured version, explicitly select it in live mode.

Edge checks compare every direct displayed edge, including cycle edges.
For legacy saved outputs made when `--cycles` defaulted to false, the
library can additionally retain an edge to an ancestor of a node's
displayed expansion or an outgoing edge of an unused module displayed as
a leaf. Those omissions are counted and reported by the test. Other extra
edges and missing displayed edges fail. Newer saved outputs include cycle
edges, so comparisons are exact. See Bazel 7.1.0's
[ModOptions](https://github.com/bazelbuild/bazel/blob/7.1.0/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/modcommand/ModOptions.java)
and [ModExecutor](https://github.com/bazelbuild/bazel/blob/7.1.0/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/modcommand/ModExecutor.java),
and the changed [7.7.0 default](https://github.com/bazelbuild/bazel/blob/7.7.0/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/modcommand/ModOptions.java).

Native live mode requests `--cycles` explicitly and checks the exact
direct edge set.

## Recreate the fixture ZIP

Run the following from `e2e/testdata/`. Each file is fetched from the
manifest's pinned commit and checked against the recorded SHA-256 before
writing the archive. The fixed entry order, timestamp and Unix file mode
make the archive deterministic for the same Python and compression library.
The per-file hashes establish reproducibility across tooling versions.

```sh
python3 - <<'PY'
from hashlib import sha256
from pathlib import Path
import json
import urllib.request
import zipfile

manifest = json.loads(Path("release_matrix_registry_manifest.json").read_text())
base = "https://raw.githubusercontent.com/bazelbuild/bazel-central-registry/"
base += manifest["revision"] + "/"

with zipfile.ZipFile("release_matrix_registry.zip.new", "w") as archive:
    for entry in manifest["files"]:
        path = entry["path"]
        with urllib.request.urlopen(base + path, timeout=30) as response:
            data = response.read()
        if sha256(data).hexdigest() != entry["sha256"]:
            raise ValueError(f"unexpected digest for {path}")
        info = zipfile.ZipInfo(path)
        info.create_system = 3
        info.external_attr = 0o100644 << 16
        archive.writestr(
            info, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=9
        )
Path("release_matrix_registry.zip.new").replace("release_matrix_registry.zip")
PY
```

When adding a matrix fixture or a Bazel release, review any missing coordinates
against an explicit BCR commit and record their hashes before recreating the
bundle. Never replace missing modules with fabricated metadata.
