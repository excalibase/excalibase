package handler

import (
	"net/http"

	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// guardAndIAM gives a test org handler its suspension guard and the IAM routes, with the feature on.
func guardAndIAM(orgHandler *OrgHandler, store *pgstore.Store) {
	orgHandler.SetOrgGuard(suspendedOrgGuard())
	orgHandler.SetIAM(NewIAMHandler(store, store, store).WithServiceAccounts(store), func(next http.Handler) http.Handler { return next })
}
