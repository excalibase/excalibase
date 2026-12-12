package main

import (
	"context"
	"crypto/rand"
	"log/slog"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sshhostkey"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sshBastionHostKeyRetry is the wait between tries while the vault is sealed
// or away at boot.
const sshBastionHostKeyRetry = 30 * time.Second

// startSSHBastionHostKey stores the SSH bastion's host key in the vault once,
// in the background, while the feature is on (EXC-966). Every replica tries;
// the vault lets one write land. The returned stop waits for the try to end.
func startSSHBastionHostKey(cfg config.AppConfig, secrets sshhostkey.Secrets) func() {
	if secrets == nil || !cfg.Features().Enabled(context.Background(), features.SSHBastion) {
		return func() {
			// Nothing was started, so there is nothing to stop.
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sshhostkey.Keep(ctx, secrets, rand.Reader, sshBastionHostKeyRetry, slog.Default())
	}()
	return func() {
		cancel()
		<-done
	}
}

// startSSHKeyBackground starts the key sweeper and the host-key store together;
// the returned stop ends both.
func startSSHKeyBackground(cfg config.AppConfig, sqlStore storage.PlatformStore, mail email.Sender, secrets sshhostkey.Secrets) func() {
	stopSweeper := startSSHKeySweeper(cfg, sqlStore, mail)
	stopHostKey := startSSHBastionHostKey(cfg, secrets)
	return func() {
		stopHostKey()
		stopSweeper()
	}
}
