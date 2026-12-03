package apphost

import "testing"

// EXC-926: a redeploy, rollback or resume renders from the frozen config, so it must carry the egress profile.
func TestDeployConfigFreezesTheEgressProfile(t *testing.T) {
	app := &App{ID: "a", ProjectID: "p", Name: "cloudflared", Egress: EgressCloudflareTunnel}
	rebuilt := ConfigFromApp(app).ToApp("a", "p", "cloudflared")
	if rebuilt.Egress != EgressCloudflareTunnel {
		t.Fatalf("egress = %q, want %q", rebuilt.Egress, EgressCloudflareTunnel)
	}
}
