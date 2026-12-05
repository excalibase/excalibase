package domain

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A project's blocked addresses (EXC-923) are client addresses refused at the
// public port of that one database. They are rendered as the deny list of the
// Service's loadBalancerSourceRanges, and only where the datapath is told to
// read the list as a deny list.

// ErrInvalidDBBan marks a ban that cannot be applied as asked.
var ErrInvalidDBBan = errors.New("invalid blocked address")

// ErrDBBanLimit is a project already holding as many bans as the datapath
// carries, none of which may be dropped to make room.
var ErrDBBanLimit = errors.New("this database already blocks the most addresses it may; lift one first")

const (
	// MaxActiveDBBans bounds one project's list: the datapath carries one
	// entry per Service port and ban.
	MaxActiveDBBans = 200
	// MinDBBanHours and MaxDBBanHours bound a manual ban: an hour to 30 days.
	MinDBBanHours = 1
	MaxDBBanHours = 30 * 24
	// MaxDBBanNote is the longest note, in bytes.
	MaxDBBanNote = 200

	minBanIPv4Prefix = 16
	minBanIPv6Prefix = 32
)

// DBBanReason says why an address is blocked.
type DBBanReason string

const (
	DBBanReasonManual DBBanReason = "manual"
	// The detector's reasons stay apart so a rule can be told from another and
	// a new one added without renaming these.
	DBBanReasonFailedLogins    DBBanReason = "failed-logins"
	DBBanReasonConnectionFlood DBBanReason = "connection-flood"
)

// String is the reason as stored.
func (r DBBanReason) String() string { return string(r) }

// DBBanOrigin says who placed a ban. Only an administrator's ban is never
// dropped to make room.
type DBBanOrigin string

const (
	DBBanOriginAdmin DBBanOrigin = "admin"
	DBBanOriginAuto  DBBanOrigin = "auto"
)

// DBBanMode is how a project's bans stand: rendered, kept behind the owner's
// allow-list, or not applicable to a single host.
type DBBanMode string

const (
	DBBanModeEnforced DBBanMode = "enforced"
	DBBanModeStored   DBBanMode = "stored"
	DBBanModeHostOnly DBBanMode = "host-only"
)

// DBEndpointBan is one blocked address or range of one project's database.
type DBEndpointBan struct {
	ProjectID string
	// CIDR is the canonical prefix; a single address carries /32 or /128.
	CIDR      string
	Reason    DBBanReason
	Origin    DBBanOrigin
	Note      string
	CreatedBy string
	CreatedAt time.Time
	ExpiresAt time.Time
	Hits      int64
}

// Active reports whether the ban still applies at now.
func (b DBEndpointBan) Active(now time.Time) bool {
	return b.ExpiresAt.After(now)
}

// NewManualDBBan validates an administrator's request. The address follows the
// allow-list's rules, except that a ban may not be wider than IPv4 /16 or IPv6 /32.
func NewManualDBBan(projectID, rawCIDR string, hours int, note, createdBy string, now time.Time) (DBEndpointBan, error) {
	prefix, err := parseBanPrefix(rawCIDR)
	if err != nil {
		return DBEndpointBan{}, err
	}
	if hours < MinDBBanHours || hours > MaxDBBanHours {
		return DBEndpointBan{}, fmt.Errorf("%w: block for %d to %d hours", ErrInvalidDBBan, MinDBBanHours, MaxDBBanHours)
	}
	if err := checkBanNote(note); err != nil {
		return DBEndpointBan{}, err
	}
	if createdBy == "" {
		return DBEndpointBan{}, fmt.Errorf("%w: a ban names who placed it", ErrInvalidDBBan)
	}
	return DBEndpointBan{
		ProjectID: projectID, CIDR: prefix.String(), Reason: DBBanReasonManual, Origin: DBBanOriginAdmin,
		Note: note, CreatedBy: createdBy, CreatedAt: now, ExpiresAt: now.Add(time.Duration(hours) * time.Hour),
	}, nil
}

// AuditActionDBBanAuto is the audit action of an automatic ban that was placed.
// The detector finds a repeat offender by it, so it is a contract with the audit log.
const AuditActionDBBanAuto = "db_endpoint.ban.auto"

// DBBanAutoActor is who an automatic ban names as its author.
const DBBanAutoActor = "system:dbguard"

// NewAutoDBBan is the detector's ban: one address, never a range, for a bounded
// time, under the rules of an administrator's ban (a loopback or link-local
// address is refused here too; private ranges are the detector's to skip).
func NewAutoDBBan(projectID string, address netip.Addr, reason DBBanReason, hours int, note string, now time.Time) (DBEndpointBan, error) {
	if reason != DBBanReasonFailedLogins && reason != DBBanReasonConnectionFlood {
		return DBEndpointBan{}, fmt.Errorf("%w: %q is not a reason the detector gives", ErrInvalidDBBan, reason)
	}
	if !address.IsValid() {
		return DBEndpointBan{}, fmt.Errorf("%w: not an address", ErrInvalidDBBan)
	}
	prefix, err := parseBanPrefix(netip.PrefixFrom(address, address.BitLen()).String())
	if err != nil {
		return DBEndpointBan{}, err
	}
	if hours < MinDBBanHours || hours > MaxDBBanHours {
		return DBEndpointBan{}, fmt.Errorf("%w: block for %d to %d hours", ErrInvalidDBBan, MinDBBanHours, MaxDBBanHours)
	}
	if err := checkBanNote(note); err != nil {
		return DBEndpointBan{}, err
	}
	return DBEndpointBan{
		ProjectID: projectID, CIDR: prefix.String(), Reason: reason, Origin: DBBanOriginAuto, Note: note,
		CreatedBy: DBBanAutoActor, CreatedAt: now, ExpiresAt: now.Add(time.Duration(hours) * time.Hour),
	}, nil
}

// isNoteBreak is a control character or a line or paragraph separator.
func isNoteBreak(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}

func checkBanNote(note string) error {
	if utf8.RuneCountInString(note) > MaxDBBanNote || strings.IndexFunc(note, isNoteBreak) >= 0 {
		return fmt.Errorf("%w: the note is one line of at most %d characters", ErrInvalidDBBan, MaxDBBanNote)
	}
	return nil
}

// ParseDBBanAddress canonicalises the address a ban is lifted by.
func ParseDBBanAddress(raw string) (string, error) {
	prefix, err := parseBanPrefix(raw)
	if err != nil {
		return "", err
	}
	return prefix.String(), nil
}

func parseBanPrefix(raw string) (netip.Prefix, error) {
	text := strings.TrimSpace(raw)
	prefix, err := parsePrefixOrAddr(text)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%w: %q is not an address or CIDR range", ErrInvalidDBBan, text)
	}
	addr := prefix.Addr()
	switch {
	case addr.Is4In6():
		return netip.Prefix{}, fmt.Errorf("%w: %q: write the address in its IPv4 form", ErrInvalidDBBan, text)
	case prefix.Masked() != prefix:
		return netip.Prefix{}, fmt.Errorf("%w: %q has host bits set; did you mean %s?", ErrInvalidDBBan, text, prefix.Masked())
	case addr.Is4() && prefix.Bits() < minBanIPv4Prefix, addr.Is6() && prefix.Bits() < minBanIPv6Prefix:
		return netip.Prefix{}, fmt.Errorf("%w: %q is wider than a ban may be (IPv4 /%d, IPv6 /%d)", ErrInvalidDBBan, text, minBanIPv4Prefix, minBanIPv6Prefix)
	}
	if reason := unreachableSource(addr); reason != "" {
		return netip.Prefix{}, fmt.Errorf("%w: %q is a %s address, which never reaches the public port", ErrInvalidDBBan, text, reason)
	}
	return prefix, nil
}

// ActiveDBBans keeps the bans still in force, in the allow-list's order.
func ActiveDBBans(bans []DBEndpointBan, now time.Time) []DBEndpointBan {
	active := make([]DBEndpointBan, 0, len(bans))
	for _, ban := range bans {
		if ban.Active(now) {
			active = append(active, ban)
		}
	}
	slices.SortFunc(active, func(left, right DBEndpointBan) int { return compareSources(left.CIDR, right.CIDR) })
	return active
}

// DBBanRendering is what a project's Services carry for its active bans. The
// owner's allow-list wins: a listed project admits only its list, so its bans
// are kept and not rendered.
func DBBanRendering(access DBSourceAccess, active []DBEndpointBan) ([]string, DBBanMode) {
	switch access {
	case DBSourceAccessHost:
		return nil, DBBanModeHostOnly
	case DBSourceAccessListed:
		return nil, DBBanModeStored
	}
	if len(active) == 0 {
		return nil, DBBanModeEnforced
	}
	ranges := make([]string, 0, len(active))
	for _, ban := range active {
		ranges = append(ranges, ban.CIDR)
	}
	slices.SortFunc(ranges, compareSources)
	return ranges, DBBanModeEnforced
}

// DBBanRoom decides whether cidr fits among the active bans. It returns the
// address to drop first when the project is at its limit and holds an
// automatic ban, and ErrDBBanLimit when every ban is an administrator's.
func DBBanRoom(active []DBEndpointBan, cidr string) (string, error) {
	if slices.ContainsFunc(active, func(ban DBEndpointBan) bool { return ban.CIDR == cidr }) || len(active) < MaxActiveDBBans {
		return "", nil
	}
	var oldest *DBEndpointBan
	for i := range active {
		if active[i].Origin == DBBanOriginAuto && (oldest == nil || active[i].CreatedAt.Before(oldest.CreatedAt)) {
			oldest = &active[i]
		}
	}
	if oldest == nil {
		return "", ErrDBBanLimit
	}
	return oldest.CIDR, nil
}
