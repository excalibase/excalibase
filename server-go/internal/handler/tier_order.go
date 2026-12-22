package handler

import (
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// planOrder is the plans from the smallest up.
var planOrder = []domain.TierType{domain.Free, domain.Standard, domain.Enterprise}

// orderedCounts are the limits a plan may not offer more of than a plan above it (EXC-1063).
var orderedCounts = []struct {
	field string
	of    func(config.TierConfig) int
}{
	{"maxApps", func(tc config.TierConfig) int { return tc.MaxApps }},
	{"maxProjects", func(tc config.TierConfig) int {
		if tc.MaxProjects == 0 { // unlimited
			return math.MaxInt
		}
		return tc.MaxProjects
	}},
}

// planOrderKept refuses an edit that would put a plan's count above a higher plan's, and reports whether
// it may be stored. Only a count the edit changes is judged, so a row already out of order can still be saved.
// Two edits of two plans at the same instant are not serialised against each other.
func (h *TierHandler) planOrderKept(w http.ResponseWriter, r *http.Request, tier domain.TierType, edited, current config.TierConfig) bool {
	at := slices.Index(planOrder, tier)
	for i, other := range planOrder {
		if i == at {
			continue
		}
		stored, err := h.currentPlan(r.Context(), other)
		if err != nil {
			log.Printf("tier update: read the %s plan: %v", other, err)
			httpError(w, "could not read the other plans", http.StatusInternalServerError)
			return false
		}
		lower, higher, lowerTier, higherTier := edited, stored, tier, other
		if i < at {
			lower, higher, lowerTier, higherTier = stored, edited, other, tier
		}
		for _, count := range orderedCounts {
			if count.of(edited) != count.of(current) && count.of(lower) > count.of(higher) {
				httpError(w, fmt.Sprintf("%s: the %s plan (%s) may not allow more than the %s plan (%s); change the %s plan first",
					count.field, lowerTier, shownCount(count.of(lower)), higherTier, shownCount(count.of(higher)), other), http.StatusBadRequest)
				return false
			}
		}
	}
	return true
}

func shownCount(n int) string {
	if n == math.MaxInt {
		return "unlimited"
	}
	return strconv.Itoa(n)
}
