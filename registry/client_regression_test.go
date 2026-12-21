package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestTimeoutPreservesCallerHTTPClient(t *testing.T) {
	const original = time.Second
	custom := &http.Client{Timeout: original}
	client := NewClient("https://example.test", WithHTTPClient(custom), WithTimeout(2*time.Second))
	if custom.Timeout != original || client.client.Timeout != 2*time.Second {
		t.Fatalf("caller timeout %s, registry timeout %s", custom.Timeout, client.client.Timeout)
	}
}

func TestClientRejectsNullObjects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `null`)
	}))
	defer server.Close()
	client := NewClient(server.URL, WithValidation(false))
	ctx := context.Background()
	if _, err := client.GetMetadata(ctx, "example"); err == nil {
		t.Error("null metadata accepted")
	}
	if _, err := client.GetSource(ctx, "example", "1.0"); err == nil {
		t.Error("null source accepted")
	}
	if _, err := client.GetRegistryConfig(ctx); err == nil {
		t.Error("null registry config accepted")
	}
}

func TestClientVersionMetadataUsesNormalizedCoordinates(t *testing.T) {
	var sourceRequests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/modules/example/metadata.json":
			fmt.Fprint(w, `{"versions":["1.0"]}`)
		case "/modules/example/1.0/source.json":
			sourceRequests.Add(1)
			fmt.Fprint(w, `{"url":"https://example.test/archive.tar.gz"}`)
		default:
			t.Errorf("unexpected registry request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := NewClient(server.URL, WithValidation(false))
	for _, v := range []string{"1.0+build", "1.0", "1.0+other"} {
		info, err := client.GetModuleVersion(context.Background(), "example", v)
		if err != nil || info.Version != v {
			t.Fatalf("GetModuleVersion(%s) = %+v, %v", v, info, err)
		}
	}
	if got := sourceRequests.Load(); got != 1 {
		t.Fatalf("source fetched %d times for one normalized version, want once", got)
	}
}

func TestStrictValidatorRejectsTrailingJSON(t *testing.T) {
	v := NewValidator()
	metadata := `{"homepage":"https://example.test","maintainers":[{"name":"Maintainer"}],"repository":["https://example.test"],"versions":["1.0"]}`
	source := `{"url":"https://example.test/archive.tar.gz","integrity":"sha256-abc"}`
	for _, trailing := range []string{` {}`, ` trailing`, ` null`} {
		if err := v.ValidateMetadata([]byte(metadata + trailing)); err == nil {
			t.Errorf("accepted metadata with suffix %q", trailing)
		}
		if err := v.ValidateSource([]byte(source + trailing)); err == nil {
			t.Errorf("accepted source with suffix %q", trailing)
		}
	}
	if err := v.ValidateMetadata([]byte(metadata + "\n ")); err != nil {
		t.Fatal(err)
	}
	if err := v.ValidateSource([]byte(source + "\n ")); err != nil {
		t.Fatal(err)
	}
}

func TestValidatorLocalPathSource(t *testing.T) {
	v := NewValidator()
	if err := v.ValidateSource([]byte(`{"type":"local_path","path":"../module"}`)); err != nil {
		t.Fatalf("valid local_path source rejected: %v", err)
	}
	if err := v.ValidateSource([]byte(`{"type":"local_path"}`)); err == nil {
		t.Fatal("local_path source without path accepted")
	}
	if err := v.ValidateMetadataStruct(nil); err == nil {
		t.Fatal("nil metadata accepted")
	}
	if err := v.ValidateSourceStruct(nil); err == nil {
		t.Fatal("nil source accepted")
	}
}
