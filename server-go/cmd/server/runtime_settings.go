package main

import "github.com/excalibase/provisioning-poc/internal/config"

// runtimeSettingsError is the first function-runtime or abuse-triage setting that cannot work.
func runtimeSettingsError(cfg config.AppConfig) error {
	if err := cfg.CheckDenoRuntimeImage(); err != nil {
		return err
	}
	if err := cfg.CheckDenoProvisioningURL(); err != nil {
		return err
	}
	return nil
}
