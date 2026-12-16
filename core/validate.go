package core

import (
	"errors"
	"net/url"
	"strings"
)

const (
	controlChars = "\x00\r\n"
	targetUnsafe = ",\r\n\t\x00"

	SchemeHTTP  = "http"
	SchemeHTTPS = "https"
)

// HasControl reports a NUL, CR, or LF, which no value from a user, profile, or
// IPC peer may carry.
func HasControl(s string) bool { return strings.ContainsAny(s, controlChars) }

// UnsafeTarget reports a character that would break a rule target line.
func UnsafeTarget(s string) bool { return strings.ContainsAny(s, targetUnsafe) }

var errWebURL = errors.New("not a plain web URL")

// CheckWebURL accepts an http(s) URL with a host and without credentials,
// fragment, opaque part, or control characters; httpsOnly refuses http.
func CheckWebURL(raw string, httpsOnly bool) error {
	parsed, err := url.Parse(raw)
	if err != nil || HasControl(raw) || strings.Contains(raw, "#") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" {
		return errWebURL
	}
	if parsed.Scheme != SchemeHTTPS && (httpsOnly || parsed.Scheme != SchemeHTTP) {
		return errWebURL
	}
	return nil
}
