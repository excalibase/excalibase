package handler

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// appLoginCredential is reserved by the platform but held by the customer: pgroles documents that
// customers hold excalibase_app's password. The owner login ("admin") and logins a customer created
// are not reserved, so the reserved list already lets them through.
const appLoginCredential = "excalibase_app"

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

// customerSecretPath reports whether path, a vault path under projects/{projectID}/, is a secret the
// project's own users stored and may therefore see by name.
func customerSecretPath(projectID, path string) bool {
	rest, found := strings.CutPrefix(path, "projects/"+projectID+"/")
	if !found {
		return false
	}
	if login, isLogin := strings.CutPrefix(rest, "credentials/"); isLogin {
		return customerLogin(login)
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

// customerLogin decides a credentials/<login> entry by who owns the login: the app login
// and any single-segment login the platform does not reserve (pgroles.IsReserved) are the
// customer's; every platform login and every nested entry (jwt_keys/...) stays hidden.
func customerLogin(login string) bool {
	if login == "" || strings.Contains(login, "/") {
		return false
	}
	return login == appLoginCredential || !pgroles.IsReserved(login)
}
