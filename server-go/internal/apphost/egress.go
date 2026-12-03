package apphost

import "fmt"

// Egress profiles say where an app may connect to (EXC-926). The default is
// the internet less private ranges; a narrower profile can only be set by a
// template and is kept through every later edit of the app.
const (
	EgressDefault = ""
	// EgressCloudflareTunnel reaches only Cloudflare's tunnel edge and the project's own databases.
	EgressCloudflareTunnel = "cloudflare-tunnel"
)

func validateEgress(profile string) error {
	switch profile {
	case EgressDefault, EgressCloudflareTunnel:
		return nil
	}
	return fmt.Errorf("unknown egress profile %q", profile)
}
