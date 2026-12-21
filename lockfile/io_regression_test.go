package lockfile

import (
	"errors"
	"io"
	"testing"
)

func TestParseRejectsNullLockfile(t *testing.T) {
	if _, err := Parse([]byte("null")); err == nil {
		t.Fatal("null lockfile accepted")
	}
}

func TestMarshalNilFactAsNull(t *testing.T) {
	lf := New()
	lf.Facts["extension"] = nil
	data, err := lf.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(parsed.Facts["extension"]); got != "null" {
		t.Fatalf("nil fact became %q, want null", got)
	}
}

type shortWriter struct{}

func (shortWriter) Write(data []byte) (int, error) { return len(data) - 1, nil }

func TestWriteToReportsShortWrite(t *testing.T) {
	if _, err := New().WriteTo(shortWriter{}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("expected short-write error, got %v", err)
	}
}
