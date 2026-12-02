package abusetriage

import "testing"

func TestPeakBucket_StepsEveryGrowthFactor(t *testing.T) {
	cases := []struct {
		peak, growth float64
		want         int
	}{
		{1, 2, 0}, {1.9, 2, 0}, {2, 2, 1}, {3.9, 2, 1}, {4, 2, 2}, {60, 2, 5}, {64, 2, 6},
		{0, 2, minBucket}, {-3, 2, minBucket}, {0.5, 2, -1},
	}
	for _, c := range cases {
		if got := PeakBucket(c.peak, c.growth); got != c.want {
			t.Errorf("PeakBucket(%v, %v) = %d, want %d", c.peak, c.growth, got, c.want)
		}
	}
}

func TestPeakBucket_AGrowthFactorBelowOneNeverRetriages(t *testing.T) {
	if PeakBucket(100, 1) != PeakBucket(1e9, 1) || PeakBucket(100, 0.5) != PeakBucket(1e9, 0.5) {
		t.Fatal("a nonsense growth factor must put every peak in one bucket")
	}
}
