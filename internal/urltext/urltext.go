// Package urltext renders URLs for error messages.
package urltext

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Display renders raw for messages. It drops the userinfo, query and
// fragment, which can hold credentials or signed-URL tokens, and
// percent-encodes every byte outside printable ASCII so no control character
// reaches a terminal. A value that does not parse is cut at its first '?' or
// '#', and only its scheme is shown when it contains an '@', which may belong
// to a password.
func Display(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Opaque == "" && !schemelessUserinfo(u, raw) {
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		return printable(u.String())
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if strings.Contains(raw, "@") {
		scheme := ""
		if i := strings.Index(raw, "://"); i >= 0 {
			scheme = raw[:i+3]
		}
		raw = scheme + "<redacted>"
	}
	return printable(raw)
}

// schemelessUserinfo reports a value without a scheme whose '@' comes before
// the first '/', such as "token@host/x": url.Parse takes it for a path, but
// the part before the '@' is a credential.
func schemelessUserinfo(u *url.URL, raw string) bool {
	if u.Scheme != "" {
		return false
	}
	at := strings.Index(raw, "@")
	slash := strings.Index(raw, "/")
	return at >= 0 && (slash < 0 || at < slash)
}

// RedactError returns err, the error of an HTTP request, with the URL of the
// *url.Error in its chain shown by Display. A *url.Error is replaced by a
// copy that keeps its cause; a wrapped one keeps the chain for errors.Is and
// errors.As and redacts only the message.
func RedactError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	redacted := &url.Error{Op: ue.Op, URL: Display(ue.URL), Err: ue.Err}
	if err == error(ue) {
		return redacted
	}
	return &redactedError{msg: strings.ReplaceAll(err.Error(), ue.Error(), redacted.Error()), err: err}
}

// redactedError is an error chain whose message has a URL redacted.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

func printable(s string) string {
	var b strings.Builder
	for i := range len(s) {
		if s[i] > ' ' && s[i] < 0x7f {
			b.WriteByte(s[i])
		} else {
			fmt.Fprintf(&b, "%%%02X", s[i])
		}
	}
	return b.String()
}
