package config

import "testing"

func TestSSHBastionPublicAddress(t *testing.T) {
	cases := map[string]struct {
		host, port string
		wantHost   string
		wantPort   int
		wantErr    bool
	}{
		"an ip and port":             {host: "203.0.113.10", port: "2222", wantHost: "203.0.113.10", wantPort: 2222},
		"a host name, spaces around": {host: " ssh.example.com ", port: " 22 ", wantHost: "ssh.example.com", wantPort: 22},
		"an ipv6 address":            {host: "2001:db8::10", port: "2222", wantHost: "2001:db8::10", wantPort: 2222},
		"nothing configured":         {},
		// Half an address is never completed with a guess.
		"no port":             {host: "203.0.113.10"},
		"no host":             {port: "2222"},
		"port out of range":   {host: "203.0.113.10", port: "70000", wantErr: true},
		"port zero":           {host: "203.0.113.10", port: "0", wantErr: true},
		"port not a number":   {host: "203.0.113.10", port: "ssh", wantErr: true},
		"a shell in the name": {host: "ssh.example.com;rm -rf ~", port: "2222", wantErr: true},
		"a substitution":      {host: "$(id).example.com", port: "2222", wantErr: true},
		"a leading dash":      {host: "-oProxyCommand=x", port: "2222", wantErr: true},
		"a url":               {host: "ssh://example.com", port: "2222", wantErr: true},
		"a user in the name":  {host: "root@example.com", port: "2222", wantErr: true},
		"an ipv6 zone":        {host: "fe80::1%eth0", port: "2222", wantErr: true},
	}
	for name, tc := range cases {
		env := map[string]string{envSSHBastionPublicHost: tc.host, envSSHBastionPublicPort: tc.port}
		host, port, err := SSHBastionPublicAddress(func(key string) string { return env[key] })
		if (err != nil) != tc.wantErr || host != tc.wantHost || port != tc.wantPort {
			t.Errorf("%s: got (%q, %d, %v), want (%q, %d, error %v)", name, host, port, err, tc.wantHost, tc.wantPort, tc.wantErr)
		}
	}
}
