package main

import "os"

// envOr returns os.Getenv(key) or fallback when empty. Local helper to keep
// main.go's per-feature config blocks readable.
func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
