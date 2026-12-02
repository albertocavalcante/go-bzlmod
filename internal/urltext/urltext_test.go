package urltext

import (
	"errors"
	"fmt"
	"net/url"
	"testing"
)

func TestDisplay(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://bcr.bazel.build", "https://bcr.bazel.build"},
		{"https://user:secret@registry.example/base", "https://registry.example/base"},
		{"https://token@registry.example/base", "https://registry.example/base"},
		{"https://registry.example/base?token=abc", "https://registry.example/base"},
		{"https://registry.example/base#frag", "https://registry.example/base"},
		{"https://registry.example/base?", "https://registry.example/base"},
		{"https://u:p@registry.example/a/b?x=1#y", "https://registry.example/a/b"},
		{"file:///srv/registry", "file:///srv/registry"},
		{"https://registry.example/\x1b[31mred", "https://registry.example/%1B[31mred"},
		// Unparseable: cut at '?' or '#', and nothing after the scheme when an
		// '@' could belong to a password.
		{"https://us er:pa ss@host/x?t=1", "https://<redacted>"},
		{"https://host/%zz?token=abc", "https://host/%zz"},
		{"user:p@ss", "<redacted>"},
		// No scheme: an '@' before the first '/' is userinfo, not a path.
		{"user@host", "<redacted>"},
		{"token@host/x", "<redacted>"},
		{"modules/a@1.0/MODULE.bazel", "modules/a@1.0/MODULE.bazel"},
	} {
		if got := Display(tc.raw); got != tc.want {
			t.Errorf("Display(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestRedactError(t *testing.T) {
	cause := errors.New("EOF")
	err := RedactError(&url.Error{Op: "Get", URL: "https://user:secret@registry.example/m?token=abc", Err: cause})
	if got, want := err.Error(), `Get "https://registry.example/m": EOF`; got != want {
		t.Errorf("RedactError() = %q, want %q", got, want)
	}
	if !errors.Is(err, cause) {
		t.Error("RedactError() dropped the cause")
	}
	if other := errors.New("other"); RedactError(other) != other {
		t.Error("RedactError() changed an error without a URL")
	}

	inner := &url.Error{Op: "Get", URL: "https://user:secret@registry.example/m", Err: cause}
	wrapped := RedactError(fmt.Errorf("fetch m@1: %w", inner))
	if got, want := wrapped.Error(), `fetch m@1: Get "https://registry.example/m": EOF`; got != want {
		t.Errorf("RedactError(wrapped) = %q, want %q", got, want)
	}
	if !errors.Is(wrapped, cause) {
		t.Error("RedactError(wrapped) dropped the chain")
	}
}
