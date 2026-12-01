package main

import (
	"context"
	"strings"
	"testing"
)

type stubSampler struct{}

func (stubSampler) Sample(context.Context) {}

func TestMeasurementBootFlags_ReviewWithoutTheMeterRefusesToStart(t *testing.T) {
	err := measurementFlagsError(false, true)
	if err == nil || !strings.Contains(err.Error(), "FEATURE_NETMETER") {
		t.Fatalf("review on, meter off sees no data and passes every app: %v", err)
	}
	for _, c := range []struct{ meter, review bool }{{false, false}, {true, false}, {true, true}} {
		if err := measurementFlagsError(c.meter, c.review); err != nil {
			t.Errorf("meter %v review %v: %v", c.meter, c.review, err)
		}
	}
}

func TestMeasurementBuilt_AFlagThatBuiltNothingRefusesToStart(t *testing.T) {
	built := stubSampler{}
	cases := []struct {
		name              string
		meterOn, reviewOn bool
		meter, detector   any
		tablesKept        bool
		wantErr           string
	}{
		{"all off", false, false, nil, nil, false, ""},
		{"meter on and built", true, false, built, nil, true, ""},
		{"meter on, not built", true, false, nil, nil, true, "FEATURE_NETMETER"},
		{"review on, not built", true, true, built, nil, true, "FEATURE_BEHAVIOURREVIEW"},
		{"on but no metrics tables", true, true, built, built, false, "metrics"},
		{"both built", true, true, built, built, true, ""},
	}
	for _, c := range cases {
		err := measurementBuiltError(c.meterOn, c.reviewOn, c.meter != nil, c.detector != nil, c.tablesKept)
		if (c.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
		}
	}
}
