package cpclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
)

type denyEntryAnswer struct {
	CIDR      *string    `json:"cidr"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

type denyListAnswer struct {
	Cursor   string             `json:"cursor"`
	Snapshot *bool              `json:"snapshot"`
	Entries  *[]denyEntryAnswer `json:"entries"`
}

// DenyAfter pulls the bans changed since after, or a snapshot when after is
// empty. An answer with a bad cursor, no entry list, an entry without a
// network or an expiry, or changes where a snapshot was asked is an error, so
// the copy is left as it was: an entry with no expiry would read as a lifted
// ban. A network that does not parse or is not masked is passed through as text:
// the server skips, counts and logs it and applies the rest, so one bad row
// cannot stop every ban update, and it can neither lift a ban nor read as one.
func (c *Client) DenyAfter(ctx context.Context, after string) (sshbastion.DenyPage, error) {
	query := url.Values{}
	if after != "" {
		query.Set("after", after)
	}
	var answer denyListAnswer
	if err := c.call(ctx, http.MethodGet, pathDenyList, query, nil, maxDenyReply, &answer); err != nil {
		return sshbastion.DenyPage{}, err
	}
	if !cursorShape.MatchString(answer.Cursor) || answer.Snapshot == nil || answer.Entries == nil || (after == "" && !*answer.Snapshot) {
		return sshbastion.DenyPage{}, fmt.Errorf("deny-list: %w", errBadAnswer)
	}
	page := sshbastion.DenyPage{Cursor: answer.Cursor, Snapshot: *answer.Snapshot, Entries: make([]sshbastion.DenyEntry, len(*answer.Entries))}
	for i, entry := range *answer.Entries {
		if entry.CIDR == nil || entry.ExpiresAt == nil {
			return sshbastion.DenyPage{}, fmt.Errorf("deny-list: %w", errBadAnswer)
		}
		page.Entries[i] = sshbastion.DenyEntry{CIDR: *entry.CIDR, ExpiresAt: entry.ExpiresAt.UTC()}
	}
	return page, nil
}

// The client is every control-plane part the bastion's server takes.
var (
	_ sshbastion.Authorizer = (*Client)(nil)
	_ sshbastion.ReportSink = (*Client)(nil)
	_ sshbastion.Rechecker  = (*Client)(nil)
	_ sshbastion.DenySource = (*Client)(nil)
	_ sshbastion.EventSink  = (*Client)(nil)
)
