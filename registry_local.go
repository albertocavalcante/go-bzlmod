package gobzlmod

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/albertocavalcante/go-bzlmod/registry"
)

// localRegistry provides module data from a local file system path.
// This enables airgap/offline workflows where modules are pre-downloaded
// or vendored into a local directory.
//
// The directory should follow the standard registry layout:
//
//	{root}/modules/{name}/{version}/MODULE.bazel
//	{root}/modules/{name}/metadata.json
//
// Create with file:// URLs:
//
//	// Unix
//	reg := Registry("file:///path/to/registry")
//
//	// Windows
//	reg := Registry("file:///C:/path/to/registry")
//
// Or use newLocalRegistry directly with a native path:
//
//	reg := newLocalRegistry("/path/to/registry")      // Unix
//	reg := newLocalRegistry("C:\\path\\to\\registry") // Windows
type localRegistry struct {
	evaluation    registryEvaluation
	rootPath      string
	cache         sync.Map // map[string]*ModuleInfo keyed by "name@version"
	metadataCache sync.Map // map[string]*registry.Metadata keyed by module name

	// url is the registry URL as configured, without a trailing slash; the
	// trace keys files by it, as Bazel's IndexRegistry.constructUrl does.
	url   string
	trace *registryFileTrace
}

// newLocalRegistry creates a registry client for a local directory.
//
// The path should be an absolute path to a directory with the standard
// registry layout. Use file:// URLs with Registry() for a cleaner API.
// The path can use either forward slashes or the native OS separator.
func newLocalRegistry(rootPath string) *localRegistry {
	return &localRegistry{
		rootPath: filepath.Clean(rootPath),
	}
}

// fileURLPath extracts the path from a file:// URL, percent-decoded as
// Bazel's file URL reads decode it, so file:///tmp/my%20registry is
// "/tmp/my registry". localhost is this machine, and on Windows another host
// is a UNC share.
//
// Examples:
//
//	Unix:    file:///tmp/registry          -> /tmp/registry
//	Any:     file://localhost/tmp/registry -> /tmp/registry
//	Windows: file:///C:/Users/registry     -> C:/Users/registry
//	Windows: file://server/share/registry  -> \\server\share\registry
func fileURLPath(raw string) string {
	return fileURLPathOn(raw, isWindows)
}

// fileURLPathOn is fileURLPath for a given platform, so the Windows rules
// are testable anywhere.
func fileURLPathOn(raw string, windows bool) string {
	path := strings.TrimPrefix(raw, "file://")
	if u, err := url.Parse(raw); err == nil && u.Opaque == "" {
		if host := fileURLHost(u); host != "" && windows {
			return `\\` + host + strings.ReplaceAll(pathpkg.Clean(u.Path), "/", `\`)
		}
		path = u.Path
	}

	// Handle Windows paths: file:///C:/path or file:///c:/path -> C:/path
	// Check for drive letter pattern: /X:/ where X is a letter
	if windows && len(path) >= 3 && path[0] == '/' && isWindowsDriveLetter(path[1]) && path[2] == ':' {
		path = path[1:] // Remove leading /
	}

	// Use filepath.Clean to normalize to OS-native separators
	return filepath.Clean(path)
}

// isWindowsDriveLetter returns true if c is a valid Windows drive letter (A-Z, a-z).
func isWindowsDriveLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// BaseURL returns the file:// URL for this registry.
// The URL uses forward slashes regardless of OS, per RFC 8089.
func (r *localRegistry) BaseURL() string {
	return pathToFileURL(r.rootPath)
}

// GetModuleFile reads a MODULE.bazel file from the local registry.
func (r *localRegistry) GetModuleFile(ctx context.Context, moduleName, version string) (*ModuleInfo, error) {
	if err := registry.ValidateModuleCoordinate(moduleName, version); err != nil {
		return nil, err
	}
	version = registry.NormalizeVersion(version)
	cacheKey := moduleName + "@" + version
	if cached, ok := r.cache.Load(cacheKey); ok {
		return cached.(*ModuleInfo), nil
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	modulePath := filepath.Join(r.rootPath, "modules", moduleName, version, "MODULE.bazel")
	traceURL := r.traceURL(moduleName, version, "MODULE.bazel")
	data, err := readLocalRegistryFile(r.rootPath, modulePath) // #nosec G304 -- path is constructed from registry root, not user input
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			r.trace.recordMissing(traceURL)
			return nil, &RegistryError{
				StatusCode: 404,
				ModuleName: moduleName,
				Version:    version,
				URL:        pathToFileURL(modulePath),
			}
		}
		return nil, fmt.Errorf("read local module file %s: %w", modulePath, err)
	}

	moduleInfo, err := r.evaluation.parse(ctx, moduleName, version, data)
	if err != nil {
		return nil, fmt.Errorf("parse local module file %s: %w", modulePath, err)
	}

	r.cache.Store(cacheKey, moduleInfo)
	r.trace.record(traceURL, data)
	return moduleInfo, nil
}

// GetModuleSource reads source.json from the local registry.
func (r *localRegistry) GetModuleSource(ctx context.Context, moduleName, version string) (*registry.Source, error) {
	if err := registry.ValidateModuleCoordinate(moduleName, version); err != nil {
		return nil, err
	}
	version = registry.NormalizeVersion(version)
	cacheKey := moduleName + "@" + version + ":source"
	if cached, ok := r.cache.Load(cacheKey); ok {
		return cached.(*registry.Source), nil
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	sourcePath := filepath.Join(r.rootPath, "modules", moduleName, version, "source.json")
	traceURL := r.traceURL(moduleName, version, "source.json")
	data, err := readLocalRegistryFile(r.rootPath, sourcePath) // #nosec G304 -- path is constructed from registry root, not user input
	if err != nil {
		if os.IsNotExist(err) {
			r.trace.recordMissing(traceURL)
			return nil, &RegistryError{
				StatusCode: 404,
				ModuleName: moduleName,
				Version:    version,
				URL:        pathToFileURL(sourcePath),
			}
		}
		return nil, fmt.Errorf("read local source file %s: %w", sourcePath, err)
	}

	var source *registry.Source
	if err := json.Unmarshal(data, &source); err != nil {
		return nil, fmt.Errorf("parse local source file %s: %w", sourcePath, err)
	}

	if source == nil {
		return nil, fmt.Errorf("source for %s@%s must be a JSON object", moduleName, version)
	}
	r.cache.Store(cacheKey, source)
	r.trace.record(traceURL, data)
	return source, nil
}

// traceURL is the URL the trace keys a registry file by: the configured
// registry URL, or BaseURL for a registry made from a path, followed by
// "modules" and parts.
func (r *localRegistry) traceURL(parts ...string) string {
	return cmp.Or(r.url, r.BaseURL()) + "/modules/" + strings.Join(parts, "/")
}

func (r *localRegistry) registryFileHashesSnapshot() map[string]*string {
	return r.trace.snapshot()
}

func (r *localRegistry) registryFileTrace() *registryFileTrace {
	return r.trace
}

// GetModuleMetadata reads metadata.json from the local registry.
func (r *localRegistry) GetModuleMetadata(ctx context.Context, moduleName string) (*registry.Metadata, error) {
	if err := registry.ValidateModuleName(moduleName); err != nil {
		return nil, err
	}
	if cached, ok := r.metadataCache.Load(moduleName); ok {
		return cached.(*registry.Metadata), nil
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	metadataPath := filepath.Join(r.rootPath, "modules", moduleName, "metadata.json")
	data, err := readLocalRegistryFile(r.rootPath, metadataPath) // #nosec G304 -- path is constructed from registry root, not user input
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &RegistryError{
				StatusCode: 404,
				ModuleName: moduleName,
				URL:        pathToFileURL(metadataPath),
			}
		}
		return nil, fmt.Errorf("read local metadata %s: %w", metadataPath, err)
	}

	if len(bytes.TrimSpace(data)) == 0 {
		return nil, blankMetadataError(moduleName)
	}
	var metadata *registry.Metadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, fmt.Errorf("parse local metadata %s: %w", metadataPath, err)
	}

	if metadata == nil {
		return nil, fmt.Errorf("metadata for %s must be a JSON object", moduleName)
	}
	r.metadataCache.Store(moduleName, metadata)
	return metadata, nil
}

// pathToFileURL converts a native file path to a file:// URL.
// Uses forward slashes and handles Windows drive letters correctly.
func pathToFileURL(path string) string {
	// A UNC path maps to a file URL with a host and a share path.
	if unc, ok := strings.CutPrefix(path, `\\`); ok {
		host, share, _ := strings.Cut(strings.ReplaceAll(unc, `\`, "/"), "/")
		return (&url.URL{Scheme: "file", Host: host, Path: "/" + share}).String()
	}
	urlPath := filepath.ToSlash(path)
	// On Windows, prefix drive letters with a slash.
	if isWindows && len(urlPath) >= 2 && isWindowsDriveLetter(urlPath[0]) && urlPath[1] == ':' {
		urlPath = "/" + urlPath
	}
	return (&url.URL{Scheme: "file", Path: urlPath}).String()
}

// Verify localRegistry implements Registry
var _ Registry = (*localRegistry)(nil)

// isFileURL checks if a URL is a file:// URL.
func isFileURL(raw string) bool {
	return strings.HasPrefix(raw, "file:/")
}

// createRegistryClientWithAllOptionsAndTrace creates a registry client with all optional parameters including logger.
// Handles file:// URLs for local registries and http(s):// for remote.
// If client is nil, creates a default client with connection pooling.
// If cache is nil, no external caching is used (only applies to remote registries).
// If timeout is positive, it overrides the client's timeout (for remote registries).
// If logger is nil, logging is disabled.
//
// A file:// registry whose directory does not exist is an empty registry:
// every lookup is not found, as in Bazel, whose IndexRegistry.grabFile raises
// NotFoundException for a missing file (Bazel 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/IndexRegistry.java#L146).
func createRegistryClientWithAllOptionsAndTrace(raw string, client *http.Client, cache ModuleCache, timeout time.Duration, logger *slog.Logger, trace *registryFileTrace) Registry {
	if isFileURL(raw) {
		path := fileURLPath(raw)
		if _, err := os.Stat(path); logger != nil && os.IsNotExist(err) {
			logger.Debug("local registry directory does not exist; every lookup in it is not found", "path", path)
		}
		// Local registries don't use external cache (they're already local).
		// Bazel records their files' hashes too, but keeps them out of the
		// lockfile (see ToLockfile).
		local := newLocalRegistry(path)
		local.url, local.trace = strings.TrimSuffix(raw, "/"), trace
		return local
	}
	return newRegistryClientWithAllOptionsAndTrace(raw, client, cache, timeout, logger, trace)
}

// readLocalRegistryFile confines reads even when registry entries are symlinks.
func readLocalRegistryFile(rootPath, path string) ([]byte, error) {
	relative, err := filepath.Rel(rootPath, path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if filepath.Base(relative) == "MODULE.bazel" {
		return readBoundedModuleFile(root.FS(), filepath.ToSlash(relative), maxStaticModuleBytes)
	}
	return root.ReadFile(relative)
}
