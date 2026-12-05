package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// Realtime on a single host's DocumentDB project (EXC-929). The document
// watcher decodes the data tables logically, so the server needs wal_level
// logical, which it reads only at start. The settings go in with ALTER SYSTEM,
// as WAL archiving's do (a project with backups already decodes logically), so
// they live in the data directory and survive pause, resume and restores.

// ErrDocumentDBRealtimeNeedsRestart refuses to restart a running project's
// database without the caller's say-so: its clients are cut off meanwhile.
var ErrDocumentDBRealtimeNeedsRestart = errors.New("realtime needs the database restarted once (logical decoding is read only at start)")

// SetDocumentDBRealtime decides whether new DocumentDB projects are set up
// for realtime (the documentdbrealtime feature).
func (p *DockerPostgreSQLProvisioner) SetDocumentDBRealtime(on bool) { p.documentDBRealtime = on }

// EnableDocumentDBRealtime gives a running DocumentDB container the realtime
// settings. When the server does not decode logically yet it is restarted
// once, and only with allowRestart, followed by its gateway, whose network
// namespace went with it. walCap "" keeps postgres' own WAL limit for slots.
func (p *DockerPostgreSQLProvisioner) EnableDocumentDBRealtime(ctx context.Context, projectID, containerID, walCap string, allowRestart bool) (bool, error) {
	restart, err := p.documentDBNeedsRestart(ctx, containerID)
	if err != nil {
		return false, err
	}
	if restart && !allowRestart {
		return false, ErrDocumentDBRealtimeNeedsRestart
	}
	if err := p.writeDocumentDBRealtimeSettings(ctx, containerID, walCap, restart); err != nil {
		return false, err
	}
	if !restart {
		return false, nil
	}
	if err := RestartDocumentDBGateway(ctx, p.docker, projectID); err != nil {
		return true, fmt.Errorf("restart the gateway after the database: %w", err)
	}
	return true, nil
}

// decodeLogically is the new project's half: no gateway is running yet.
func (p *DockerPostgreSQLProvisioner) decodeLogically(ctx context.Context, containerID, walCap string) error {
	restart, err := p.documentDBNeedsRestart(ctx, containerID)
	if err != nil {
		return err
	}
	return p.writeDocumentDBRealtimeSettings(ctx, containerID, walCap, restart)
}

func (p *DockerPostgreSQLProvisioner) documentDBNeedsRestart(ctx context.Context, containerID string) (bool, error) {
	out, err := p.maintenancePsql(ctx, containerID, "SHOW wal_level;\n")
	if err != nil {
		return false, fmt.Errorf("read wal_level: %w", err)
	}
	return lastLine(out) != "logical", nil
}

// writeDocumentDBRealtimeSettings writes the settings, then reloads, or
// restarts the database when restart says a setting is read only at start.
func (p *DockerPostgreSQLProvisioner) writeDocumentDBRealtimeSettings(ctx context.Context, containerID, walCap string, restart bool) error {
	if _, err := p.maintenancePsql(ctx, containerID, documentDBRealtimeSettingsSQL(walCap)); err != nil {
		return fmt.Errorf("write the realtime settings: %w", err)
	}
	if !restart {
		return nil
	}
	if err := p.docker.StopContainer(ctx, containerID); err != nil {
		return fmt.Errorf("stop to decode logically: %w", err)
	}
	if err := p.StartHoldingPort(ctx, containerID); err != nil {
		return fmt.Errorf("start to decode logically (the database is stopped): %w", err)
	}
	return p.waitForMaintenance(ctx, containerID)
}

// documentDBRealtimeSettingsSQL is one ALTER SYSTEM per setting, each its own
// transaction as ALTER SYSTEM needs, and a reload for the ones that take it.
func documentDBRealtimeSettingsSQL(walCap string) string {
	settings := config.DocumentDBRealtimeSettings()
	if walCap != "" {
		settings = append(settings, config.Setting{Name: "max_slot_wal_keep_size", Value: walCap})
	}
	var script strings.Builder
	for _, setting := range settings {
		script.WriteString("ALTER SYSTEM SET " + setting.Name + " = " + quoteSQLString(setting.Value) + ";\n")
	}
	script.WriteString("SELECT pg_catalog.pg_reload_conf();\n")
	return script.String()
}

// documentDBBootstrapScript is the SQL a new DocumentDB container gets before
// its gateway starts: the extension and the gateway's roles, then, with
// realtime, the shared realtime SQL Kubernetes' initdb runs too.
func documentDBBootstrapScript(realtime bool) string {
	statements := config.DocumentDBBootstrapSQL()
	if realtime {
		statements = append(statements, config.DocumentDBRealtimeSQL()...)
	}
	return strings.Join(statements, ";\n") + ";\n"
}

// slotWALCap is the tier's cap on the WAL a stalled slot holds, or "" for
// postgres' own when the tier names no disk.
func slotWALCap(tier config.TierConfig) string {
	walCap, err := tier.SlotWALKeepSize()
	if err != nil {
		return ""
	}
	return walCap
}
