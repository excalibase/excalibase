package service

import (
	"errors"
	"testing"
)

func TestAnUnrecordedSwitchSaysToSwitchAgainAndNothingOfTheStore(t *testing.T) {
	cause := errors.New("dial tcp 10.43.0.9:5432: connection refused")
	err := UnrecordedSwitch(cause)
	words, ok := CustomerWords(err)
	want := "traffic moved back but the switch could not be recorded: switch back again to record it"
	if !ok || words != want || !errors.Is(err, cause) {
		t.Errorf("words %q %v, error %v", words, ok, err)
	}
	if empty, ok := CustomerWords(UnrecordedSwitch(errors.New(""))); !ok || empty != want {
		t.Errorf("an empty cause: %q %v", empty, ok)
	}
}
