package domain

import "strings"

// customerSecretPrefixes are the vault paths under projects/{id}/ that hold what the project's own
// users stored. Anything else under that prefix belongs to the platform (database logins, registry
// pull credential, bucket keys, service credentials, the MFA key) and stays out of what a customer sees.
// A new kind of path is hidden until it is added here on purpose.
var customerSecretPrefixes = []string{
	"apps/",
	"shared/",
	"edgefn/",
	"auth/providers/",
	"registries/",
	"logdrains/",
	"storage-s3/",
}

// customerSecretNames are single secrets (no tail) the project's users own.
var customerSecretNames = []string{"auth/hooks", "auth/captcha"}

// CustomerSecretPath reports whether path, a vault path under projects/{projectID}/, is a secret the
// project's own users stored and may therefore see by name.
func CustomerSecretPath(projectID, path string) bool {
	rest, found := strings.CutPrefix(path, "projects/"+projectID+"/")
	if !found {
		return false
	}
	for _, name := range customerSecretNames {
		if rest == name {
			return true
		}
	}
	for _, prefix := range customerSecretPrefixes {
		if strings.HasPrefix(rest, prefix) {
			return true
		}
	}
	return false
}
