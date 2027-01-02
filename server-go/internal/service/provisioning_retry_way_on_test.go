package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A retry whose copies find no room names the way the customer has without us, and stays the refusal it was.
func TestARetryWithNoRoomNamesTheWayWithOneCopy(t *testing.T) {
	for copies, named := range map[int]bool{3: true, 1: false} {
		f := newRetryFixture(t)
		setOrgTier(f.svc, "org1", domain.Standard)
		f.change(t, func(row *domain.DatabaseInstance) { row.Tier, row.Copies = domain.Standard, copiesOf(copies) })
		f.mock.Capacity = roomyNodes(1)
		if copies == 1 {
			f.mock.Capacity.Nodes[0].AllocatableCPUMilli, f.mock.Capacity.AllocatableCPUMilli = 10, 10
		}
		_, err := f.retry()
		var refusal *RoomRefusal
		if !errors.As(err, &refusal) || !isRoomRefusal(err) {
			t.Fatalf("%d copies: %v, want a refusal for room", copies, err)
		}
		if strings.Contains(err.Error(), "add another database to this project") != named {
			t.Errorf("%d copies: the customer reads %q", copies, err)
		}
	}
}
