package config

// ServerlessWakerIngress is how the chart lets clients reach the serverless waker
// (SERVERLESS_WAKER_INGRESS): "cilium" is the only way in. Anything else, empty included, means none is named,
// and no database is put to sleep (EXC-995).
func ServerlessWakerIngress() string {
	return envOr("SERVERLESS_WAKER_INGRESS", "")
}
