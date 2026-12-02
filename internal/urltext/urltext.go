// Package urltext renders URLs for error messages.
package urltext

import (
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
	if u, err := url.Parse(raw); err == nil && u.Opaque == "" {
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

// RedactError returns err, the error of an HTTP request, with the URL a
// *url.Error carries shown by Display; the cause is kept.
func RedactError(err error) error {
	if ue, ok := err.(*url.Error); ok {
		return &url.Error{Op: ue.Op, URL: Display(ue.URL), Err: ue.Err}
	}
	return err
}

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
