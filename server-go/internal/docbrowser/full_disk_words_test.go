package docbrowser

import (
	"strings"
	"testing"
)

// The way out is the disk in Settings, as the plan allows, or support: never a plan to choose (EXC-1640).
func TestAFullDiskNamesWaysOutThatExist(t *testing.T) {
	want := "make the disk larger in Settings if your plan allows a larger one, or write to support."
	if got := ErrDiskFull.Error(); !strings.HasSuffix(got, want) {
		t.Errorf("message = %q", got)
	}
}
