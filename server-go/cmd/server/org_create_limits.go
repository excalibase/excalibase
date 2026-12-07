package main

import (
	"net/http"
	"time"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// orgCreateBudget is how many organization creates one user may attempt per
// hour. An account owns one free org, so a few attempts cover typos and
// taken slugs.
const orgCreateBudget = 10

func newOrgCreateLimiter(counter ratelimit.Counter) func(http.Handler) http.Handler {
	return sharedLimit(counter, "org-create", custommw.PerUser, orgCreateBudget, time.Hour)
}
