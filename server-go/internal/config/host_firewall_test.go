package config

import "testing"

// Rootless Podman has no guard to wait for, and its healthchecks may not even run (no user systemd timers).
func TestHostFirewallContainerIsNoneOnRootlessPodman(t *testing.T) {
	const firewall = "excalibase-host-firewall"
	for name, tc := range map[string]struct{ uid, want string }{
		"docker, socket not uid 0":    {uid: "", want: firewall},
		"docker, a non-root socket":   {uid: "1000", want: firewall},
		"rootless podman, socket uid": {uid: "0", want: ""},
	} {
		if got := hostFirewallContainerOf(tc.uid, firewall); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestHostFirewallContainerIsReadFromTheEnvironment(t *testing.T) {
	t.Setenv("HOST_FIREWALL_CONTAINER", "excalibase-host-firewall")
	t.Setenv("ENGINE_SOCKET_UID", "")
	if got := Load().HostFirewallContainer; got != "excalibase-host-firewall" {
		t.Fatalf("docker: %q", got)
	}
	t.Setenv("ENGINE_SOCKET_UID", "0")
	if got := Load().HostFirewallContainer; got != "" {
		t.Fatalf("rootless Podman: %q", got)
	}
}
