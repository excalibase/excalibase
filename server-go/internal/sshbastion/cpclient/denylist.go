package cpclient

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
)

type denyEntryAnswer struct {
	CIDR      string     `json:"cidr"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

type denyListAnswer struct {
	Cursor   string             `json:"cursor"`
	Snapshot *bool              `json:"snapshot"`
	Entries  *[]denyEntryAnswer `json:"entries"`
}

// DenyAfter pulls the bans changed since after, or a snapshot when after is
// empty. An answer with a bad cursor, no entry list, or any entry without a
// masked network or an expiry is an error, so the copy is left as it was: an
// entry with no expiry would read as a lifted ban.
func (c *Client) DenyAfter(ctx context.Context, after string) (sshbastion.DenyPage, error) {
	query := url.Values{}
	if after != "" {
		query.Set("after", after)
	}
	var answer denyListAnswer
	if err := c.call(ctx, http.MethodGet, pathDenyList, query, nil, maxDenyReply, &answer); err != nil {
		return sshbastion.DenyPage{}, err
	}
	if !cursorShape.MatchString(answer.Cursor) || answer.Snapshot == nil || answer.Entries == nil {
		return sshbastion.DenyPage{}, fmt.Errorf("deny-list: %w", errBadAnswer)
	}
	page := sshbastion.DenyPage{Cursor: answer.Cursor, Snapshot: *answer.Snapshot, Entries: make([]sshbastion.DenyEntry, len(*answer.Entries))}
	for i, entry := range *answer.Entries {
		prefix, err := netip.ParsePrefix(entry.CIDR)
		if err != nil || prefix != prefix.Masked() || entry.ExpiresAt == nil {
			return sshbastion.DenyPage{}, fmt.Errorf("deny-list: %w", errBadAnswer)
		}
		page.Entries[i] = sshbastion.DenyEntry{CIDR: entry.CIDR, ExpiresAt: entry.ExpiresAt.UTC()}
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
