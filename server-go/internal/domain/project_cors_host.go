package domain

import (
	"fmt"
	"strings"
)

const (
	maxCorsHostLength  = 253
	maxCorsLabelLength = 63
)

// notOriginSchemes never appear in a browser's Origin header. Native apps
// (capacitor://, tauri://) do send their own scheme, so only these are refused.
var notOriginSchemes = map[string]bool{
	"ftp": true, "ftps": true, "sftp": true, "ssh": true, "ws": true, "wss": true,
	"file": true, "data": true, "blob": true, "about": true, "javascript": true, "mailto": true,
}

// checkCorsScheme refuses a scheme that is no web or app origin.
func checkCorsScheme(entry, scheme string) error {
	if !notOriginSchemes[scheme] {
		return nil
	}
	return fmt.Errorf("%w: %q must start with http:// or https:// (a native app may use its own scheme)", ErrInvalidCorsOrigin, entry)
}

// checkCorsHost refuses a host a browser would never send: a browser puts the
// xn-- (punycode) form in Origin, so a stored unicode host would never match.
func checkCorsHost(entry, host string) error {
	for _, r := range host {
		if r > 127 {
			return fmt.Errorf("%w: %q has characters outside a-z, 0-9 and hyphen; use the xn-- (punycode) form of that host", ErrInvalidCorsOrigin, entry)
		}
	}
	if len(host) > maxCorsHostLength {
		return fmt.Errorf("%w: the host in %q is longer than %d characters", ErrInvalidCorsOrigin, entry, maxCorsHostLength)
	}
	if strings.Contains(host, ":") {
		return nil
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) > maxCorsLabelLength {
			return fmt.Errorf("%w: a part of the host in %q is longer than %d characters", ErrInvalidCorsOrigin, entry, maxCorsLabelLength)
		}
	}
	return nil
}
