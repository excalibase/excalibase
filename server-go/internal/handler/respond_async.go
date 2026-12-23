package handler

import (
	"net/http"
	"strings"
)

// prefersRespondAsync is RFC 7240: the caller would rather be answered 202 than wait.
func prefersRespondAsync(r *http.Request) bool {
	for _, value := range r.Header.Values("Prefer") {
		for _, pref := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(pref), "respond-async") {
				return true
			}
		}
	}
	return false
}
