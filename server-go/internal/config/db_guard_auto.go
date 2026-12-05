package config

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// DBGuardAuto is the automatic ban detector's settings as written (EXC-923):
// raw, so that a bad value is reported by Settings with its variable's name.
type DBGuardAuto struct {
	Interval       string
	Window         string
	LoginThreshold string
	ConnThreshold  string
	BanHours       string
	RepeatBanHours string
	MaxPerTick     string
	DryRun         string
	ConnEnforce    string
	Protected      string
}

// DBGuardAutoSettings is the validated detector setting.
type DBGuardAutoSettings struct {
	Interval       time.Duration
	Window         time.Duration
	LoginThreshold int
	ConnThreshold  int
	BanHours       int
	RepeatBanHours int
	MaxPerTick     int
	// DryRun logs and audits the bans it would place and places none.
	DryRun bool
	// ConnEnforce lets the connection rule place bans. Off, its candidates are
	// only audited as would-be bans: a SYN is counted, not a finished handshake,
	// and a forged source address would ban its victim.
	ConnEnforce bool
	// Protected are ranges never banned, on top of the built-in ones.
	Protected []netip.Prefix
}

const (
	// What an unset switch means: the detector only audits, and floods never ban.
	guardOn  = "true"
	guardOff = "false"

	envGuardInterval  = "DB_GUARD_AUTO_INTERVAL"
	envGuardWindow    = "DB_GUARD_AUTO_WINDOW"
	envGuardLogins    = "DB_GUARD_AUTO_LOGIN_THRESHOLD"
	envGuardConns     = "DB_GUARD_AUTO_CONN_THRESHOLD"
	envGuardBanHours  = "DB_GUARD_AUTO_BAN_HOURS"
	envGuardRepeat    = "DB_GUARD_AUTO_REPEAT_BAN_HOURS"
	envGuardMaxPerRun = "DB_GUARD_AUTO_MAX_PER_TICK"
	envGuardDryRun    = "DB_GUARD_AUTO_DRY_RUN"
	envGuardConnForce = "DB_GUARD_AUTO_CONN_ENFORCE"
	envGuardProtected = "DB_GUARD_AUTO_PROTECTED_RANGES"

	maxGuardBanHours  = 30 * 24
	maxGuardThreshold = 1_000_000
	maxGuardPerTick   = 100
)

func loadDBGuardAuto() DBGuardAuto {
	return DBGuardAuto{
		Interval:       os.Getenv(envGuardInterval),
		Window:         os.Getenv(envGuardWindow),
		LoginThreshold: os.Getenv(envGuardLogins),
		ConnThreshold:  os.Getenv(envGuardConns),
		BanHours:       os.Getenv(envGuardBanHours),
		RepeatBanHours: os.Getenv(envGuardRepeat),
		MaxPerTick:     os.Getenv(envGuardMaxPerRun),
		DryRun:         os.Getenv(envGuardDryRun),
		ConnEnforce:    os.Getenv(envGuardConnForce),
		Protected:      os.Getenv(envGuardProtected),
	}
}

// guardDefaults are what an unset variable means.
var guardDefaults = DBGuardAuto{
	Interval: "1m", Window: "5m", LoginThreshold: "20", ConnThreshold: "600",
	BanHours: "1", RepeatBanHours: "24", MaxPerTick: "10", DryRun: guardOn, ConnEnforce: guardOff,
}

func blankOr(raw, fallback string) string {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	return raw
}

// Settings validates every value, an unset one as its default; the first bad one is named.
func (g DBGuardAuto) Settings() (DBGuardAutoSettings, error) {
	g = DBGuardAuto{
		Interval: blankOr(g.Interval, guardDefaults.Interval), Window: blankOr(g.Window, guardDefaults.Window),
		LoginThreshold: blankOr(g.LoginThreshold, guardDefaults.LoginThreshold), ConnThreshold: blankOr(g.ConnThreshold, guardDefaults.ConnThreshold),
		BanHours: blankOr(g.BanHours, guardDefaults.BanHours), RepeatBanHours: blankOr(g.RepeatBanHours, guardDefaults.RepeatBanHours),
		MaxPerTick: blankOr(g.MaxPerTick, guardDefaults.MaxPerTick), DryRun: blankOr(g.DryRun, guardDefaults.DryRun), ConnEnforce: blankOr(g.ConnEnforce, guardDefaults.ConnEnforce), Protected: g.Protected,
	}
	var settings DBGuardAutoSettings
	var err error
	if settings.Interval, err = guardDuration(envGuardInterval, g.Interval, 10*time.Second, 10*time.Minute); err != nil {
		return settings, err
	}
	if settings.Window, err = guardDuration(envGuardWindow, g.Window, time.Minute, time.Hour); err != nil {
		return settings, err
	}
	for _, field := range []struct {
		name, raw string
		low, high int
		into      *int
	}{
		{envGuardLogins, g.LoginThreshold, 1, maxGuardThreshold, &settings.LoginThreshold},
		{envGuardConns, g.ConnThreshold, 1, maxGuardThreshold, &settings.ConnThreshold},
		{envGuardBanHours, g.BanHours, 1, maxGuardBanHours, &settings.BanHours},
		{envGuardRepeat, g.RepeatBanHours, 1, maxGuardBanHours, &settings.RepeatBanHours},
		{envGuardMaxPerRun, g.MaxPerTick, 1, maxGuardPerTick, &settings.MaxPerTick},
	} {
		if *field.into, err = guardInt(field.name, field.raw, field.low, field.high); err != nil {
			return settings, err
		}
	}
	if settings.RepeatBanHours < settings.BanHours {
		return settings, fmt.Errorf("%s (%d) must not be shorter than %s (%d)", envGuardRepeat, settings.RepeatBanHours, envGuardBanHours, settings.BanHours)
	}
	if settings.DryRun, err = strconv.ParseBool(strings.TrimSpace(g.DryRun)); err != nil {
		return settings, fmt.Errorf("%s: %q is not true or false", envGuardDryRun, g.DryRun)
	}
	if settings.ConnEnforce, err = strconv.ParseBool(strings.TrimSpace(g.ConnEnforce)); err != nil {
		return settings, fmt.Errorf("%s: %q is not true or false", envGuardConnForce, g.ConnEnforce)
	}
	settings.Protected, err = guardRanges(g.Protected)
	return settings, err
}

func guardDuration(name, raw string, low, high time.Duration) (time.Duration, error) {
	value, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || value < low || value > high || value%time.Second != 0 {
		return 0, fmt.Errorf("%s: %q is not a whole number of seconds from %s to %s", name, raw, low, high)
	}
	return value, nil
}

func guardInt(name, raw string, low, high int) (int, error) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value < low || value > high {
		return 0, fmt.Errorf("%s: %q is not a number from %d to %d", name, raw, low, high)
	}
	return value, nil
}

func guardRanges(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var ranges []netip.Prefix
	for _, entry := range strings.Split(raw, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(entry))
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a CIDR range", envGuardProtected, strings.TrimSpace(entry))
		}
		ranges = append(ranges, prefix.Masked())
	}
	return ranges, nil
}

func (g DBGuardAuto) validate() error {
	_, err := g.Settings()
	return err
}

// CheckDBGuardAuto refuses to start with the automatic detector on and what it
// reads or acts through missing: the ban feature itself, and Loki. A single
// host has no public database port to ban at, so it needs none.
func (c AppConfig) CheckDBGuardAuto() error {
	if c.ProvisionerMode != "k8s" || !c.Features().Enabled(context.Background(), features.DBGuardAuto) {
		return nil
	}
	if !c.Features().Enabled(context.Background(), features.DBGuard) {
		return errors.New("FEATURE_DBGUARDAUTO needs FEATURE_DBGUARD: the detector places its bans through the blocked-address feature")
	}
	if c.LokiURL == "" {
		return errors.New("FEATURE_DBGUARDAUTO needs LOKI_URL: failed logins and flows are read from Loki")
	}
	return nil
}
