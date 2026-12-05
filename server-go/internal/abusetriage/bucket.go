package abusetriage

import "math"

// minBucket is the bucket of a peak that is not a positive number.
const minBucket = -1000

// bucketEpsilon keeps an exact power of the growth factor from landing one bucket low.
const bucketEpsilon = 1e-9

// PeakBucket is how many times a peak has grown by the review rule's growth factor
// since 1. A review is triaged again only when its peak reaches a higher bucket.
// A growth factor that is not above 1 puts every peak in one bucket, so it never re-triages.
func PeakBucket(peak, growth float64) int {
	if growth <= 1 {
		return 0
	}
	if peak <= 0 {
		return minBucket
	}
	return int(math.Floor(math.Log(peak)/math.Log(growth) + bucketEpsilon))
}
