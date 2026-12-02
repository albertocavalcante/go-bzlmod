package gobzlmod

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A file:// registry whose directory does not exist is an empty registry,
// as in Bazel (IndexRegistry.grabFile raises NotFoundException): a single
// one reports the module as not found, and a chain moves on to the next
// registry. It is never fetched over HTTP.
func TestMissingFileRegistryIsEmpty(t *testing.T) {
	missing := "file://" + filepath.ToSlash(filepath.Join(t.TempDir(), "missing"))
	root := ContentSource(discoveryModule("root", "1.0") + discoveryDep("alpha", "1.0"))
	files := map[string]string{"/modules/alpha/1.0/MODULE.bazel": discoveryModule("alpha", "1.0")}

	var requests atomic.Int64
	_, err := Resolve(context.Background(), root, WithRegistries(missing), WithHTTPClient(discoveryHTTPClient(files, &requests)))
	var regErr *RegistryError
	if !errors.As(err, &regErr) || regErr.StatusCode != 404 || !strings.HasPrefix(regErr.URL, missing+"/modules/alpha/1.0/") {
		t.Fatalf("single missing registry: got %v, want a not-found RegistryError for %s", err, missing)
	}
	if requests.Load() != 0 {
		t.Fatalf("single missing registry: %d HTTP requests, want none", requests.Load())
	}

	_, err = Resolve(context.Background(), root, WithRegistries(missing), WithHTTPClient(&http.Client{}))
	if !errors.As(err, &regErr) || strings.Contains(err.Error(), "protocol scheme") {
		t.Fatalf("single missing registry, default transport: got %v, want a not-found RegistryError", err)
	}

	list, err := Resolve(context.Background(), root, WithRegistries(missing, "http://registry.test"),
		WithHTTPClient(discoveryHTTPClient(files, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if got := resolvedCoordinates(list); len(got) != 1 || got[0] != "alpha@1.0" {
		t.Fatalf("chain resolved %v, want [alpha@1.0]", got)
	}
}

// The missing directory is still reported, at debug level.
func TestMissingFileRegistryIsLogged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	_, _ = Resolve(context.Background(), ContentSource(discoveryModule("root", "1.0")+discoveryDep("alpha", "1.0")),
		WithRegistries("file://"+filepath.ToSlash(dir)), WithLogger(logger))
	if !strings.Contains(logs.String(), `msg="local registry directory does not exist; every lookup in it is not found" path=`+dir) {
		t.Errorf("logs lack the missing directory:\n%s", logs.String())
	}
}
