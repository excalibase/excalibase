package storage

import (
	"slices"
	"testing"
	"time"
)

// A second reset before the copy is ready adds to the work of the first: no role is lost, and the
// position and cutoff are those of the later reset, whichever of the two is written last.
func TestMergePendingSessionEnd(t *testing.T) {
	first := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	older := PendingSessionEnd{ProjectID: "proj-a", Pod: "pod-3", Roles: []string{"owner", "app"}, Position: "0/10", ResetAt: first}
	newer := PendingSessionEnd{ProjectID: "proj-a", Pod: "pod-3", Roles: []string{"app", "reader"}, Position: "0/20", ResetAt: first.Add(time.Minute)}

	if got := MergePendingSessionEnd(PendingSessionEnd{}, newer); got.Position != "0/20" || !slices.Equal(got.Roles, newer.Roles) {
		t.Errorf("nothing stored: %+v, want the written row", got)
	}
	for name, pair := range map[string][2]PendingSessionEnd{"later written last": {older, newer}, "earlier written last": {newer, older}} {
		t.Run(name, func(t *testing.T) {
			stored := slices.Clone(pair[0].Roles)
			got := MergePendingSessionEnd(pair[0], pair[1])
			if got.Position != "0/20" || !got.ResetAt.Equal(newer.ResetAt) {
				t.Errorf("position %s cutoff %s, want the later reset's", got.Position, got.ResetAt)
			}
			if !slices.Equal(got.Roles, []string{"app", "owner", "reader"}) {
				t.Errorf("roles %v, want those of both", got.Roles)
			}
			if !slices.Equal(pair[0].Roles, stored) {
				t.Errorf("the stored row's roles changed to %v", pair[0].Roles)
			}
		})
	}
}
