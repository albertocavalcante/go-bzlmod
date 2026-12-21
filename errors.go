package gobzlmod

import (
	"errors"
	"fmt"

	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// Sentinel errors for common registry failures.
var (
	// ErrModuleNotFound indicates the requested module does not exist in any registry.
	ErrModuleNotFound = errors.New("module not found")

	// ErrVersionNotFound indicates the requested version does not exist.
	ErrVersionNotFound = errors.New("version not found")

	// ErrRateLimited indicates the registry is rate limiting requests.
	ErrRateLimited = errors.New("rate limited")

	// ErrUnauthorized indicates authentication is required or failed.
	ErrUnauthorized = errors.New("unauthorized")
)

// UnsupportedInputError reports syntax that static resolution cannot evaluate.
// Callers can use errors.Is(err, errors.ErrUnsupported) or errors.As.
type UnsupportedInputError struct {
	Directive string
	Attribute string
	Reason    string
	// Line and Column locate the construct in the input, counting from 1.
	// Both are zero when the position is not known.
	Line, Column int
	// File names the included file the construct is in, as the include()
	// label's path. It is empty for the file that was parsed itself.
	File string

	// at is the expression the error is about, to tell which file it is in.
	at build.Expr
}

func (e *UnsupportedInputError) Error() string {
	var msg string
	switch {
	case e.Reason != "":
		msg = "unsupported MODULE.bazel input: " + e.Directive + ": " + e.Reason
	case e.Attribute != "":
		msg = "unsupported MODULE.bazel input: " + e.Directive + "." + e.Attribute + " requires a literal value"
	default:
		msg = "unsupported MODULE.bazel directive: " + e.Directive
	}
	switch {
	case e.Line > 0 && e.File != "":
		msg += fmt.Sprintf(" (%s, line %d, column %d)", e.File, e.Line, e.Column)
	case e.Line > 0:
		msg += fmt.Sprintf(" (line %d, column %d)", e.Line, e.Column)
	}
	return msg
}

// Unwrap identifies unsupported static resolution inputs.
func (e *UnsupportedInputError) Unwrap() error { return errors.ErrUnsupported }

// BadModuleError reports a module file that Bazel itself rejects, in
// Bazel's words.
type BadModuleError struct {
	Message string
}

func (e *BadModuleError) Error() string { return e.Message }
