package handler

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apptemplate"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const sampleTunnelToken = "fake-tunnel-token"

// EXC-926: a template's typed-in values reach the service and nothing else.
func TestTemplateDeployPassesTheInputs(t *testing.T) {
	api := &fakeTemplates{result: &service.TemplateDeployResult{TemplateID: "cloudflare-tunnel"}}
	body := `{"inputs":{"TUNNEL_TOKEN":"` + sampleTunnelToken + `"}}`
	w := callTemplates(templateRouter(api, developerAccess), http.MethodPost, "/cloudflare-tunnel/deploy", body)
	if w.Code != http.StatusAccepted || api.opts.Inputs["TUNNEL_TOKEN"] != sampleTunnelToken || len(api.opts.Inputs) != 1 {
		t.Fatalf("%d %s inputs=%d", w.Code, w.Body, len(api.opts.Inputs))
	}
	if strings.Contains(w.Body.String(), sampleTunnelToken) {
		t.Fatal("the answer repeats the token")
	}
}

// A body that holds five tokens of the longest size still fits; a larger one is refused.
func TestTemplateDeployBodyHoldsTheLargestInputs(t *testing.T) {
	api := &fakeTemplates{result: &service.TemplateDeployResult{}}
	var inputs []string
	for i := range apptemplate.MaxInputs {
		inputs = append(inputs, fmt.Sprintf(`"INPUT_%d":"%s"`, i, strings.Repeat("A", apptemplate.MaxInputLength)))
	}
	body := `{"inputs":{` + strings.Join(inputs, ",") + `}}`
	if w := callTemplates(templateRouter(api, developerAccess), http.MethodPost, "/cloudflare-tunnel/deploy", body); w.Code != http.StatusAccepted {
		t.Fatalf("largest inputs: %d %s", w.Code, w.Body)
	}
	tooBig := `{"inputs":{"A":"` + strings.Repeat("A", maxTemplateDeployBody) + `"}}`
	if w := callTemplates(templateRouter(api, developerAccess), http.MethodPost, "/cloudflare-tunnel/deploy", tooBig); w.Code != http.StatusBadRequest {
		t.Fatalf("too big: %d", w.Code)
	}
	if w := callTemplates(templateRouter(api, developerAccess), http.MethodPost, "/cloudflare-tunnel/deploy", `{"inputs":{"A":1}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a non-string input: %d", w.Code)
	}
}

func TestTemplateDeployABadInputIsABadRequest(t *testing.T) {
	api := &fakeTemplates{err: fmt.Errorf("%w: TUNNEL_TOKEN is required", apptemplate.ErrBadInput)}
	w := callTemplates(templateRouter(api, developerAccess), http.MethodPost, "/cloudflare-tunnel/deploy", `{}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "TUNNEL_TOKEN is required") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
