package main

import (
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// wireAccessKeys gives the token routes their flags and the store that finds a key policy's org. A store that
// cannot (the file store) leaves key policies refused.
func wireAccessKeys(authHandler *handler.AuthHandler, store any, flags features.Flags) {
	authHandler.SetAccessKeyFlags(flags)
	if resolver, ok := store.(storage.KeyPolicyResolver); ok {
		authHandler.SetKeyPolicies(resolver)
	}
}
