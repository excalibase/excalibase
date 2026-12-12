package sshbastion

import "time"

// banSettings are the resolved settings of the bans, the recheck and the
// readiness watch of one server.
type banSettings struct {
	denyPullInterval     time.Duration
	denySnapshotInterval time.Duration
	recheckInterval      time.Duration
	recheckMaxMissed     int
	tunnelLifetime       time.Duration
	churn                churnSettings
	maxPendingEvents     int
	watchWindow          time.Duration
	watchMinimum         int
}

func banSettingsFrom(cfg Config) banSettings {
	return banSettings{
		denyPullInterval:     orDefault(cfg.DenyPullInterval, defaultDenyPullInterval),
		denySnapshotInterval: orDefault(cfg.DenySnapshotInterval, defaultDenySnapshotInterval),
		recheckInterval:      orDefault(cfg.RecheckInterval, defaultRecheckInterval),
		recheckMaxMissed:     orDefault(cfg.RecheckMaxMissed, defaultRecheckMaxMissed),
		tunnelLifetime:       orDefault(cfg.MaxTunnelLifetime, defaultTunnelLifetime),
		churn: churnSettings{
			shortOpen:  orDefault(cfg.ChurnShortOpen, defaultChurnShortOpen),
			limit:      orDefault(cfg.ChurnLimit, defaultChurnLimit),
			window:     orDefault(cfg.ChurnWindow, defaultChurnWindow),
			suspension: orDefault(cfg.ChurnSuspension, defaultChurnSuspension),
		},
		maxPendingEvents: orDefault(cfg.MaxPendingEvents, defaultMaxPendingEvents),
		watchWindow:      orDefault(cfg.SourceWatchWindow, defaultSourceWatchWindow),
		watchMinimum:     orDefault(cfg.SourceWatchMinimum, defaultSourceWatchMinimum),
	}
}
