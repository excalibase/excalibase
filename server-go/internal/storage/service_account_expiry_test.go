package storage

import (
	"errors"
	"testing"
	"time"
)

func TestCheckServiceAccountKeyExpiry(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		expires time.Time
		want    error
	}{
		"no expiry":          {time.Time{}, ErrServiceAccountKeyShape},
		"already past":       {now.Add(-time.Second), ErrServiceAccountKeyShape},
		"right now":          {now, ErrServiceAccountKeyShape},
		"a day":              {now.Add(24 * time.Hour), nil},
		"exactly at the cap": {now.Add(MaxServiceAccountKeyLifetime), nil},
		"a nanosecond over":  {now.Add(MaxServiceAccountKeyLifetime + time.Nanosecond), ErrServiceAccountKeyLifetime},
		"years over":         {now.Add(10 * MaxServiceAccountKeyLifetime), ErrServiceAccountKeyLifetime},
	}
	for name, one := range cases {
		if got := CheckServiceAccountKeyExpiry(now, one.expires); !errors.Is(got, one.want) {
			t.Errorf("%s: %v, want %v", name, got, one.want)
		}
	}
	if MaxServiceAccountKeyLifetime != 365*24*time.Hour {
		t.Fatalf("the cap is %v", MaxServiceAccountKeyLifetime)
	}
}
