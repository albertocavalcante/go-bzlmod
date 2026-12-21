package e2e

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/albertocavalcante/go-bzlmod/registry"
)

const (
	matrixRegistryManifest = "testdata/release_matrix_registry_manifest.json"
	matrixRegistryBundle   = "testdata/release_matrix_registry.zip"
	matrixRegistryBaseURL  = "https://raw.githubusercontent.com/bazelbuild/bazel-central-registry/"
	maxMatrixModuleSize    = 1 << 20
)

type matrixRegistryFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type matrixRegistrySnapshot struct {
	Revision string               `json:"revision"`
	Files    []matrixRegistryFile `json:"files"`
}

func loadMatrixRegistrySnapshot(t *testing.T) matrixRegistrySnapshot {
	t.Helper()
	data, err := os.ReadFile(matrixRegistryManifest)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot matrixRegistrySnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	if !validHexDigest(snapshot.Revision, 20) || len(snapshot.Files) == 0 {
		t.Fatal("release matrix registry manifest must specify a commit and module files")
	}
	return snapshot
}

func validHexDigest(value string, size int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == size
}

func validateMatrixRegistryPath(path string) error {
	parts := strings.Split(path, "/")
	if len(parts) != 4 || parts[0] != "modules" || parts[3] != "MODULE.bazel" {
		return fmt.Errorf("unexpected registry fixture path %q", path)
	}
	if err := registry.ValidateModuleCoordinate(parts[1], parts[2]); err != nil {
		return fmt.Errorf("invalid registry fixture path %q: %w", path, err)
	}
	if normalized := registry.NormalizeVersion(parts[2]); normalized != parts[2] {
		return fmt.Errorf("noncanonical registry fixture path %q", path)
	}
	return nil
}

// extractMatrixRegistry validates the complete fixture archive before exposing its
// bytes to the resolver. Neither untracked files nor missing coordinates are
// silently accepted, and manifest paths are constrained to registry module files.
func extractMatrixRegistry(archive *zip.Reader, snapshot matrixRegistrySnapshot, root string) error {
	expected := make(map[string]string, len(snapshot.Files))
	for _, entry := range snapshot.Files {
		if err := validateMatrixRegistryPath(entry.Path); err != nil {
			return err
		}
		if !validHexDigest(entry.SHA256, sha256.Size) {
			return fmt.Errorf("invalid digest for registry fixture %q", entry.Path)
		}
		if _, exists := expected[entry.Path]; exists {
			return fmt.Errorf("duplicate registry fixture path %q", entry.Path)
		}
		expected[entry.Path] = entry.SHA256
	}
	for _, file := range archive.File {
		digest, ok := expected[file.Name]
		if !ok {
			return fmt.Errorf("unexpected or duplicate archive member %q", file.Name)
		}
		if !file.Mode().IsRegular() || file.UncompressedSize64 > maxMatrixModuleSize {
			return fmt.Errorf("invalid archive member %q", file.Name)
		}
		reader, err := file.Open()
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(reader, maxMatrixModuleSize+1))
		closeErr := reader.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if len(data) > maxMatrixModuleSize || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
			return fmt.Errorf("registry fixture digest mismatch for %q", file.Name)
		}
		path := filepath.Join(root, filepath.FromSlash(file.Name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			return err
		}
		delete(expected, file.Name)
	}
	if len(expected) != 0 {
		return fmt.Errorf("missing %d registry fixture files", len(expected))
	}
	return nil
}

func unpackMatrixRegistry(t *testing.T, snapshot matrixRegistrySnapshot) string {
	t.Helper()
	archive, err := zip.OpenReader(matrixRegistryBundle)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	root := t.TempDir()
	if err := extractMatrixRegistry(&archive.Reader, snapshot, root); err != nil {
		t.Fatal(err)
	}
	return root
}

// The saved matrix is deterministic and offline by default. Native Bazel live
// and refresh runs need the full pinned registry, including source and metadata.
func releaseMatrixRegistry(t *testing.T) string {
	t.Helper()
	if registryURL := os.Getenv(releaseMatrixRegistryEnv); registryURL != "" {
		return registryURL
	}
	snapshot := loadMatrixRegistrySnapshot(t)
	if os.Getenv(releaseMatrixLiveEnv) != "" || os.Getenv(releaseMatrixRefreshEnv) != "" {
		return matrixRegistryBaseURL + snapshot.Revision
	}
	root := filepath.ToSlash(unpackMatrixRegistry(t, snapshot))
	if !strings.HasPrefix(root, "/") {
		root = "/" + root
	}
	return (&url.URL{Scheme: "file", Path: root}).String()
}

func TestReleaseMatrixRegistryBundle(t *testing.T) {
	snapshot := loadMatrixRegistrySnapshot(t)
	root := unpackMatrixRegistry(t, snapshot)
	for _, entry := range snapshot.Files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(entry.Path)))
		if err != nil {
			t.Fatal(err)
		}
		if digest := fmt.Sprintf("%x", sha256.Sum256(data)); digest != entry.SHA256 {
			t.Fatalf("extracted fixture %q: digest %s, want %s", entry.Path, digest, entry.SHA256)
		}
	}
}

func TestReleaseMatrixRegistryRejectsInconsistentBundle(t *testing.T) {
	const path = "modules/example/1.0/MODULE.bazel"
	content := []byte("module(name = \"example\", version = \"1.0\")")
	entry := matrixRegistryFile{
		Path:   path,
		SHA256: fmt.Sprintf("%x", sha256.Sum256(content)),
	}
	for _, test := range []struct {
		name    string
		entries []matrixRegistryFile
		files   map[string][]byte
		wantErr string
	}{
		{
			name:    "hash mismatch",
			entries: []matrixRegistryFile{entry},
			files:   map[string][]byte{path: []byte("changed")},
			wantErr: "digest mismatch",
		},
		{
			name:    "missing member",
			entries: []matrixRegistryFile{entry},
			wantErr: "missing 1",
		},
		{
			name:    "unlisted member",
			entries: []matrixRegistryFile{entry},
			files:   map[string][]byte{"modules/extra/1.0/MODULE.bazel": content},
			wantErr: "unexpected",
		},
		{
			name:    "invalid path",
			entries: []matrixRegistryFile{{Path: "modules/../escape/MODULE.bazel", SHA256: entry.SHA256}},
			wantErr: "invalid registry fixture path",
		},
		{
			name:    "duplicate manifest entry",
			entries: []matrixRegistryFile{entry, entry},
			wantErr: "duplicate registry fixture path",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var buf bytes.Buffer
			writer := zip.NewWriter(&buf)
			for name, data := range test.files {
				member, err := writer.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := member.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			archive, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
			if err != nil {
				t.Fatal(err)
			}
			err = extractMatrixRegistry(archive, matrixRegistrySnapshot{Files: test.entries}, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("extract error: %v, want %q", err, test.wantErr)
			}
		})
	}
}
