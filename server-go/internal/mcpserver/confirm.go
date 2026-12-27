package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	// confirmTTL is how long a confirmation token stays good.
	confirmTTL = 5 * time.Minute
	// maxPendingConfirmations bounds the store; expired tokens are given up first.
	maxPendingConfirmations = 10000
	// maxPendingPerUser keeps one account from using up the store for everyone.
	maxPendingPerUser = 30
	confirmPrefix     = "mcpc_"
	confirmBytes      = 32
)

// confirmTarget is exactly what a token destroys: the project and the one
// object in it. A token never reaches another project's object of the same id.
type confirmTarget struct {
	project string
	id      string
}

// confirmations issues and redeems the tokens of the destructive tools. They
// are kept in a store every replica reads (EXC-914), so the replica that
// answers the second call need not be the one that answered the first.
type confirmations struct {
	now   func() time.Time
	store storage.MCPConfirmStore
}

// newConfirmations keeps tokens in this process: right for one replica and for tests.
func newConfirmations() *confirmations {
	return &confirmations{now: time.Now, store: newMemoryConfirmStore()}
}

// confirmationsOn keeps tokens in store; nil keeps them in this process.
func confirmationsOn(store storage.MCPConfirmStore) *confirmations {
	if store == nil {
		return newConfirmations()
	}
	return &confirmations{now: time.Now, store: store}
}

func digest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// issue mints a token for this caller, tool and target. Only the token's hash
// is kept.
func (s *confirmations) issue(ctx context.Context, caller Caller, tool string, target confirmTarget) (string, time.Time, error) {
	raw := make([]byte, confirmBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, fmt.Errorf("make a confirmation token: %w", err)
	}
	token := confirmPrefix + base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	expires := now.Add(confirmTTL)
	err := s.store.PutMCPConfirmation(ctx, storage.MCPConfirmation{
		TokenHash: digest(token), UserID: caller.User.ID, Session: caller.Token.TokenHash,
		Tool: tool, Project: target.project, TargetID: target.id, Expires: expires,
	}, now, maxPendingPerUser, maxPendingConfirmations)
	switch {
	case errors.Is(err, storage.ErrMCPConfirmUserFull):
		return "", time.Time{}, errors.New("you have too many confirmations waiting: use one or wait a few minutes")
	case errors.Is(err, storage.ErrMCPConfirmStoreFull):
		return "", time.Time{}, errors.New("too many confirmations are waiting: try again in a few minutes")
	case err != nil:
		return "", time.Time{}, fmt.Errorf("keep the confirmation token: %w", err)
	}
	return token, expires, nil
}

// redeem spends a token. A token that is found is spent whatever follows, so a
// wrong guess at its target does not leave it usable; only a different caller
// leaves it alone, so a stranger cannot spend someone else's.
func (s *confirmations) redeem(ctx context.Context, caller Caller, token, tool string, target confirmTarget) error {
	if !strings.HasPrefix(token, confirmPrefix) {
		return errConfirmationUnknown
	}
	held, ok, err := s.store.TakeMCPConfirmation(ctx, digest(token), caller.User.ID, caller.Token.TokenHash)
	if err != nil {
		return fmt.Errorf("read the confirmation token: %w", err)
	}
	if !ok {
		return errConfirmationUnknown
	}
	if !s.now().Before(held.Expires) {
		return errConfirmationExpired
	}
	if held.Tool != tool || held.Project != target.project || held.TargetID != target.id {
		return errConfirmationElsewhere
	}
	return nil
}

var (
	errConfirmationUnknown = errors.New("confirmation_token is not valid: it was already used, was issued to another connection, or was never issued. " +
		"Call again without it to get a new one")
	errConfirmationExpired   = errors.New("confirmation_token has expired. Call again without it to get a new one")
	errConfirmationElsewhere = errors.New("confirmation_token was issued for a different tool or target, and is now spent. " +
		"Call again without it to get one for this target")
)

// destruction is one irreversible action a tool is about to take.
type destruction struct {
	tool   string
	target confirmTarget
	token  string
	// needsAdmin is set when the route that deletes sits on the admin rung, not the developer one.
	needsAdmin bool
	// describe says what would be destroyed; it is read only while the guard is on.
	describe func(ctx context.Context) (string, error)
}

// confirmArg is the argument every guarded tool takes.
type confirmArg struct {
	ConfirmationToken string `json:"confirmation_token,omitempty" jsonschema:"leave out on the first call, which deletes nothing and returns what would be destroyed plus a token; pass that token, with the same other arguments, to go ahead. Good for five minutes, once, for this exact target"`
}

// guard decides whether a destructive tool may act now. It returns the answer
// to hand back instead (nil when the action may go ahead), or an error when
// the token is not good. With the guard off, the action goes ahead.
func (c *call) guard(ctx context.Context, d destruction) (map[string]any, error) {
	if err := c.checkDeleteRights(ctx, d); err != nil {
		return nil, err
	}
	description, err := d.describe(ctx)
	if err != nil {
		return nil, err
	}
	if d.token != "" {
		if err := c.confirms.redeem(ctx, c.caller, d.token, d.tool, d.target); err != nil {
			return nil, err
		}
		c.stage = stageConfirmed
		return nil, nil
	}
	token, _, err := c.confirms.issue(ctx, c.caller, d.tool, d.target)
	if err != nil {
		return nil, err
	}
	c.stage = stageRequested
	return map[string]any{
		"confirmationRequired": true,
		"nothingChanged":       true,
		"wouldDelete":          description,
		"confirmationToken":    token,
		"expiresInSeconds":     int(confirmTTL.Seconds()),
		"next": "Nothing was deleted. Tell the user what would be deleted and ask whether to go ahead. Only if they say yes, call " + d.tool +
			" again with the same arguments and confirmation_token set to this token. It works once, for this target only. " +
			"The call that deletes is still checked against the caller's project role (the one this tool's description names), so it is refused if that role may not delete this.",
	}, nil
}

// confirmTarget asks twice before a change that deletes nothing and cannot be taken back.
func (c *call) confirmTarget(ctx context.Context, tool string, target confirmTarget, token, wouldDo string) (map[string]any, error) {
	if token != "" {
		if err := c.confirms.redeem(ctx, c.caller, token, tool, target); err != nil {
			return nil, err
		}
		c.stage = stageConfirmed
		return nil, nil
	}
	issued, _, err := c.confirms.issue(ctx, c.caller, tool, target)
	if err != nil {
		return nil, err
	}
	c.stage = stageRequested
	return map[string]any{
		"confirmationRequired": true,
		"nothingChanged":       true,
		"wouldDo":              wouldDo,
		"confirmationToken":    issued,
		"expiresInSeconds":     int(confirmTTL.Seconds()),
		"next": "Nothing was changed. Tell the user what would change and ask whether to go ahead. Only if they say yes, call " + tool +
			" again with the same arguments and confirmation_token set to this token. It works once, for this target only. The call that changes it is still judged by what the caller holds.",
	}, nil
}

// checkDeleteRights refuses a caller who may not delete here before they are asked to confirm,
// by asking the same role gates the delete routes use (EXC-824). A caller whose rights cannot be
// read is refused too: nothing is offered that the delete might then fail.
func (c *call) checkDeleteRights(ctx context.Context, d destruction) error {
	var rights struct {
		CanDelete     bool `json:"canDelete"`
		CanAdminister bool `json:"canAdminister"`
	}
	if err := c.get(ctx, projectsAPI+d.target.project+"/access/", nil, &rights); err != nil {
		return fmt.Errorf("could not check your rights on this project, so nothing was offered for deletion: %w", err)
	}
	if d.needsAdmin && !rights.CanAdminister {
		return errors.New("insufficient project role: you need the admin role on this project to do this, and this connection does not have it. Nothing was deleted")
	}
	if !rights.CanDelete {
		return errors.New("insufficient project role: you do not have the right to delete here, it needs the developer role on this project and a token that may write. Nothing was deleted")
	}
	return nil
}

// What a call did about confirmation, for the audit entry.
const (
	stageRequested = "requested"
	stageConfirmed = "confirmed"
)

func orNone(text string) string {
	if text == "" {
		return "(none)"
	}
	return text
}

// confirmNote ends the description of every tool that asks twice.
const confirmNote = " Irreversible, so it asks twice: the first call deletes nothing and returns what would be destroyed with a confirmation_token; " +
	"ask the user, then call again with the same arguments and that token."
