package config

// ServerlessWakerIngress is how the chart lets clients reach the serverless waker
// (SERVERLESS_WAKER_INGRESS): "cilium" or "cidrs". Empty means no way in is named,
// and no database is put to sleep (EXC-995).
func ServerlessWakerIngress() string {
	return envOr("SERVERLESS_WAKER_INGRESS", "")
}
