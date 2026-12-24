package handler

// What a customer reads when secrets cannot be read or kept. They name no part of the platform (EXC-1242).
const (
	errSecretStoreLocked      = "the secret store is locked, so this cannot be done now; try again in a few minutes"
	errSecretStoreUnavailable = "the secret store is not available; try again in a few minutes"
	errNoSecretStore          = "this installation cannot store secrets"
)
