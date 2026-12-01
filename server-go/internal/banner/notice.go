// Package banner is the Studio notice banner (EXC-950): a short message an
// admin posts, such as a known issue or maintenance, that every signed-in
// developer sees until it ends.
package banner

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/google/uuid"
)

type Level string

const (
	LevelInfo     Level = "info"
	LevelWarning  Level = "warning"
	LevelIncident Level = "incident"
)

const (
	MaxTextLength = 280
	MaxLinkLength = 500
	// MaxDuration and MaxLead bound a notice: one that never ends, or that starts next year, is a mistake.
	MaxDuration = 30 * 24 * time.Hour
	MaxLead     = 30 * 24 * time.Hour
	// CacheTTL is how long a replica serves the active notice without asking the database.
	CacheTTL = 15 * time.Second
	// RecentLimit is how many notices the admin's list shows.
	RecentLimit = 20
	// readTimeout bounds the one query every waiting reader shares.
	readTimeout = 3 * time.Second

	auditCreate   = "notice.create"
	auditEnd      = "notice.end"
	auditResource = "notice"
)

var (
	// ErrInvalid wraps every refusal of an input; its message is safe to show the admin.
	ErrInvalid  = errors.New("invalid notice")
	ErrNotFound = errors.New("no such open notice")
)

// Notice is one row of the notices table.
type Notice struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	Level     Level     `json:"level"`
	Link      string    `json:"link,omitempty"`
	StartsAt  time.Time `json:"startsAt"`
	EndsAt    time.Time `json:"endsAt"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

// PublicView is all a developer is told about a notice.
type PublicView struct {
	ID     string    `json:"id"`
	Text   string    `json:"text"`
	Level  Level     `json:"level"`
	Link   string    `json:"link,omitempty"`
	EndsAt time.Time `json:"endsAt"`
}

func (n Notice) Public() PublicView {
	return PublicView{ID: n.ID, Text: n.Text, Level: n.Level, Link: n.Link, EndsAt: n.EndsAt}
}

func (n Notice) activeAt(now time.Time) bool {
	return !n.StartsAt.After(now) && n.EndsAt.After(now)
}

// openAt is whether the notice has not ended, whether or not it has started.
func (n Notice) openAt(now time.Time) bool { return n.EndsAt.After(now) }

// Input is what an admin posts. StartsAt may be left zero for now.
type Input struct {
	Text     string
	Level    Level
	Link     string
	StartsAt time.Time
	EndsAt   time.Time
}

// Actor is the admin making a change.
type Actor struct{ ID, IP string }

// Store keeps the notices.
type Store interface {
	// Publish ends every open notice at now and stores n, in one transaction.
	Publish(ctx context.Context, n Notice, now time.Time) (Notice, error)
	// End closes one open notice at now (or at its start, if it has not started) and says whether it found one.
	End(ctx context.Context, id string, now time.Time) (bool, error)
	// Active is the newest notice that has started and not ended.
	Active(ctx context.Context, now time.Time) (*Notice, error)
	Recent(ctx context.Context, limit int) ([]Notice, error)
}

// AuditWriter records the admin's action.
type AuditWriter interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

type Service struct {
	store Store
	audit AuditWriter
	now   func() time.Time

	mu      sync.Mutex
	cached  *Notice
	fetched time.Time
	warm    bool
}

func NewService(store Store, audit AuditWriter) *Service {
	return &Service{store: store, audit: audit, now: time.Now}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// hiddenRune is a control, zero-width or direction-changing character: nothing an admin types on purpose.
func hiddenRune(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }

func validateText(text string) (string, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "", invalid("text is required")
	case utf8.RuneCountInString(text) > MaxTextLength:
		return "", invalid("text is at most %d characters", MaxTextLength)
	case strings.ContainsFunc(text, hiddenRune):
		return "", invalid("text is one line of plain text")
	}
	return text, nil
}

func validateLink(link string) (string, error) {
	link = strings.TrimSpace(link)
	if link == "" {
		return "", nil
	}
	if len(link) > MaxLinkLength {
		return "", invalid("link is at most %d characters", MaxLinkLength)
	}
	parsed, err := url.Parse(link)
	if err != nil || !strings.HasPrefix(link, "https://") || parsed.Hostname() == "" || parsed.User != nil ||
		strings.ContainsFunc(link, hiddenRune) || strings.ContainsFunc(parsed.Hostname(), func(r rune) bool { return r > unicode.MaxASCII }) {
		return "", invalid("link must be an https address")
	}
	return link, nil
}

func validateWindow(in Input, now time.Time) (starts, ends time.Time, err error) {
	starts = in.StartsAt
	if starts.IsZero() {
		starts = now
	}
	switch {
	case in.EndsAt.IsZero():
		return starts, ends, invalid("ends_at is required")
	case starts.After(now.Add(MaxLead)):
		return starts, ends, invalid("starts_at is at most %d days ahead", int(MaxLead.Hours()/24))
	case !in.EndsAt.After(starts):
		return starts, ends, invalid("ends_at must be after starts_at")
	case !in.EndsAt.After(now):
		return starts, ends, invalid("ends_at is already past")
	case in.EndsAt.Sub(starts) > MaxDuration:
		return starts, ends, invalid("a notice runs at most %d days", int(MaxDuration.Hours()/24))
	}
	return starts, in.EndsAt, nil
}

func validLevel(level Level) bool {
	return level == LevelInfo || level == LevelWarning || level == LevelIncident
}

// Create validates and posts a notice, ending whichever one is open.
func (s *Service) Create(ctx context.Context, actor Actor, in Input) (Notice, error) {
	now := s.now()
	text, err := validateText(in.Text)
	if err != nil {
		return Notice{}, err
	}
	if !validLevel(in.Level) {
		return Notice{}, invalid("level is info, warning or incident")
	}
	link, err := validateLink(in.Link)
	if err != nil {
		return Notice{}, err
	}
	starts, ends, err := validateWindow(in, now)
	if err != nil {
		return Notice{}, err
	}
	made, err := s.store.Publish(ctx, Notice{
		ID: uuid.NewString(), Text: text, Level: in.Level, Link: link,
		StartsAt: starts.UTC(), EndsAt: ends.UTC(), CreatedBy: actor.ID, CreatedAt: now.UTC(),
	}, now)
	if err != nil {
		return Notice{}, fmt.Errorf("publish notice: %w", err)
	}
	s.forget()
	details := fmt.Sprintf("level=%s ends=%s text=%s", made.Level, made.EndsAt.Format(time.RFC3339), made.Text)
	if err := s.record(ctx, actor, auditCreate, made.ID, details); err != nil {
		return made, fmt.Errorf("the notice is live but its audit entry failed: %w", err)
	}
	return made, nil
}

// End closes an open notice.
func (s *Service) End(ctx context.Context, actor Actor, id string) error {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 64 {
		return invalid("a notice id is required")
	}
	found, err := s.store.End(ctx, id, s.now())
	if err != nil {
		return fmt.Errorf("end notice: %w", err)
	}
	if !found {
		return ErrNotFound
	}
	s.forget()
	return s.record(ctx, actor, auditEnd, id, "")
}

func (s *Service) record(ctx context.Context, actor Actor, action, id, details string) error {
	now := s.now().UTC()
	err := s.audit.LogAudit(ctx, &domain.AuditEntry{
		UserID: actor.ID, Action: action, Resource: auditResource, ResourceID: id,
		Details: details, IPAddress: actor.IP, Timestamp: &now,
	})
	if err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}

// Recent lists the latest notices for the admin.
func (s *Service) Recent(ctx context.Context) ([]Notice, error) {
	list, err := s.store.Recent(ctx, RecentLimit)
	if err != nil {
		return nil, fmt.Errorf("list notices: %w", err)
	}
	return list, nil
}

func (s *Service) forget() {
	s.mu.Lock()
	s.warm = false
	s.mu.Unlock()
}

// Active is the notice developers see now, or nil. The answer is kept for
// CacheTTL so the banner adds no database load per request, but an expired
// notice is never served from the keep.
func (s *Service) Active(ctx context.Context) (*Notice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	if s.warm && now.Sub(s.fetched) < CacheTTL && (s.cached == nil || s.cached.activeAt(now)) {
		return s.cached, nil
	}
	found, err := s.store.Active(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("read active notice: %w", err)
	}
	s.cached, s.fetched, s.warm = found, now, true
	return found, nil
}
