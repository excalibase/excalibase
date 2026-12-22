package config

import (
	"os"
	"strings"
)

// AccountEmailHashKey is ACCOUNT_EMAIL_HASH_KEY: the key behind the digest a deleted account's address becomes
// after 20 days (EXC-1111d). It is used for nothing else, and empty while it is not set.
func AccountEmailHashKey() string { return strings.TrimSpace(os.Getenv("ACCOUNT_EMAIL_HASH_KEY")) }
