package apptemplate

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const tunnelSource = `
format: excalibase.template/v1
id: tunnel
name: Tunnel
summary: A connector that dials out.
feature: tunneltemplate
inputs:
  - name: TUNNEL_TOKEN
    label: Tunnel token
    description: From your Cloudflare dashboard.
apps:
  - name: connector
    image: cloudflare/cloudflared:2026.11.2
    internal: true
    internalPorts: [2000]
    replicas: 1
    egress: cloudflare-tunnel
    env:
      - name: TUNNEL_TOKEN
        value: "${{ input.TUNNEL_TOKEN }}"
      - name: NO_AUTOUPDATE
        value: "true"
`

const sampleToken = "fake-tunnel-token-with-a-secret-part"

func tunnelReplace(old, replacement string) string {
	return strings.Replace(tunnelSource, old, replacement, 1)
}

func buildTunnel(t *testing.T, inputs map[string]string) (*Built, error) {
	t.Helper()
	ids := 0
	return mustParse(t, tunnelSource).Build(BuildInput{
		ProjectID: "p1", Tier: "FREE", Inputs: inputs,
		NewID:  func() string { ids++; return strings.Repeat(string(rune('a'+ids)), 8) },
		Secret: func(n int) (string, error) { return strings.Repeat("S", n), nil },
	})
}

func TestParseReadsInputsFeatureAndEgress(t *testing.T) {
	tpl := mustParse(t, tunnelSource)
	if tpl.Feature != "tunneltemplate" || len(tpl.Inputs) != 1 || tpl.Inputs[0].Name != "TUNNEL_TOKEN" ||
		tpl.Inputs[0].Label != "Tunnel token" || tpl.Apps[0].Egress != apphost.EgressCloudflareTunnel {
		t.Fatalf("parsed %+v / %+v", tpl, tpl.Apps[0])
	}
	if facts := tpl.Facts(); !facts.TakesInputs || facts.GeneratesSecrets {
		t.Fatalf("facts %+v", facts)
	}
}

// Nobody connects to a tunnel connector, so it opens no private network.
func TestATunnelConnectorNeedsNoPrivateNetwork(t *testing.T) {
	if mustParse(t, tunnelSource).Facts().NeedsPrivateNetwork {
		t.Fatal("the connector is reached by nothing")
	}
	plain := tunnelReplace("    egress: cloudflare-tunnel\n", "")
	if !mustParse(t, plain).Facts().NeedsPrivateNetwork {
		t.Fatal("an ordinary internal service still needs the network")
	}
}

func TestParseRefusesBadInputsFeatureOrEgress(t *testing.T) {
	cases := map[string][3]string{
		"an undeclared input":    {`"${{ input.TUNNEL_TOKEN }}"`, `"${{ input.OTHER }}"`, "no input OTHER"},
		"an unused input":        {`        value: "${{ input.TUNNEL_TOKEN }}"`, `        value: plain`, "input TUNNEL_TOKEN is declared and not used"},
		"a lowercase input":      {"  - name: TUNNEL_TOKEN\n    label", "  - name: tunnel_token\n    label", "input name"},
		"an input twice":         {"inputs:\n", "inputs:\n  - name: TUNNEL_TOKEN\n    label: Again\n", "declared twice"},
		"an input with no label": {"    label: Tunnel token\n", "", "label"},
		"a bad feature":          {"feature: tunneltemplate", "feature: Tunnel Template", "feature"},
		"an unknown egress":      {"egress: cloudflare-tunnel", "egress: anywhere", "egress"},
		"showOnce on an input":   {`        value: "${{ input.TUNNEL_TOKEN }}"`, "        value: \"${{ input.TUNNEL_TOKEN }}\"\n        showOnce: true", "showOnce"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { refusal(t, tunnelReplace(c[0], c[1]), c[2]) })
	}
}

func TestBuildStoresTheInputAsTheAppsOwnSecret(t *testing.T) {
	built, err := buildTunnel(t, map[string]string{"TUNNEL_TOKEN": sampleToken})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	app := built.Apps[0]
	token := app.Env[0]
	if token.Kind != apphost.KindSecret || token.Value != nil || app.Egress != apphost.EgressCloudflareTunnel {
		t.Fatalf("the token must be a secret variable: %+v / egress %q", token, app.Egress)
	}
	if built.Secrets[token.Secret.Path] != sampleToken || len(built.Shown) != 0 {
		t.Fatalf("stored %d secrets, shown %d", len(built.Secrets), len(built.Shown))
	}
}

// A missing, empty, oversized, spaced or unknown input is refused, and no error repeats a value.
func TestBuildRefusesABadInputWithoutEchoingIt(t *testing.T) {
	cases := map[string]map[string]string{
		"missing":   {},
		"empty":     {"TUNNEL_TOKEN": ""},
		"too long":  {"TUNNEL_TOKEN": strings.Repeat("A", MaxInputLength+1)},
		"a space":   {"TUNNEL_TOKEN": "abc def-secretish"},
		"a newline": {"TUNNEL_TOKEN": "abc\ndef-secretish"},
		"unknown":   {"TUNNEL_TOKEN": sampleToken, "EXTRA": "def-secretish"},
	}
	for name, inputs := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := buildTunnel(t, inputs)
			if !errors.Is(err, ErrBadInput) {
				t.Fatalf("want ErrBadInput, got %v", err)
			}
			if strings.Contains(err.Error(), "secretish") || strings.Contains(err.Error(), "AAAA") {
				t.Fatal("the error repeats the value")
			}
		})
	}
}

// A template with no inputs takes none.
func TestBuildRefusesInputsToATemplateThatTakesNone(t *testing.T) {
	ids := 0
	_, err := mustParse(t, webRedisSource).Build(BuildInput{
		ProjectID: "p1", Tier: "FREE", Inputs: map[string]string{"X": "y"},
		NewID:  func() string { ids++; return fmt.Sprintf("id%07d", ids) },
		Secret: func(n int) (string, error) { return strings.Repeat("S", n), nil },
	})
	if !errors.Is(err, ErrBadInput) {
		t.Fatalf("want ErrBadInput, got %v", err)
	}
}

func TestValueSourceNamesAnInput(t *testing.T) {
	if got := ValueSource("${{ input.TUNNEL_TOKEN }}"); got != SourceInput {
		t.Fatalf("source %q", got)
	}
	if got := ValueSource("${{ input.TUNNEL_TOKEN }}${{ secret(16) }}"); got != SourceGenerated {
		t.Fatalf("a generated value still wins: %q", got)
	}
}

func TestParseRefusesTooManyInputs(t *testing.T) {
	var extra strings.Builder
	for i := range MaxInputs {
		fmt.Fprintf(&extra, "  - name: EXTRA_%d\n    label: Extra\n", i)
	}
	refusal(t, tunnelReplace("inputs:\n", "inputs:\n"+extra.String()), "at most")
}
