package apphost

import "slices"

// WithoutSecretPaths is the app as a customer reads it: a secret variable says it is held, not where the
// platform keeps it (EXC-1070). The stored app is not touched.
func (a *App) WithoutSecretPaths() *App {
	shown := *a
	shown.Env = slices.Clone(a.Env)
	for i, variable := range shown.Env {
		if variable.Secret != nil {
			shown.Env[i].Secret = &SecretRef{Key: variable.Secret.Key}
		}
	}
	return &shown
}

// KeepStoredSecretPaths gives an edit that sends a secret back as it read it, without a path, the path held for
// that variable. A variable that is not already a secret under the same name stays as sent, and is refused.
func KeepStoredSecretPaths(held, sent []EnvVar) []EnvVar {
	stored := make(map[string]SecretRef, len(held))
	for _, variable := range held {
		if variable.Kind == KindSecret && variable.Secret != nil {
			stored[variable.Name] = *variable.Secret
		}
	}
	kept := slices.Clone(sent)
	for i, variable := range kept {
		ref, ok := stored[variable.Name]
		if ok && variable.Kind == KindSecret && variable.Secret != nil && variable.Secret.Path == "" && variable.Secret.Key == ref.Key {
			kept[i].Secret = &ref
		}
	}
	return kept
}
