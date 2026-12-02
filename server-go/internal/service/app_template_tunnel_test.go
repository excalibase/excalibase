package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apptemplate"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	tunnelID    = "cloudflare-tunnel"
	tunnelToken = "fake-tunnel-token-with-a-secret-part"
)

func withFlags(rig *tplRig, on ...features.Feature) *tplRig {
	rig.svc.deps.Flags = features.NewStatic(on...)
	return rig
}

// A developer, not an admin: the connector opens no private network, so it needs no admin.
var developerWithToken = TemplateDeployOptions{Inputs: map[string]string{"TUNNEL_TOKEN": tunnelToken}}

// EXC-926: off, the template answers as if it did not exist, even with the catalog on.
func TestTunnelTemplate_HiddenAndRefusedWhileItsFlagIsOff(t *testing.T) {
	for name, flags := range map[string][]features.Feature{
		"catalog on, tunnel off": {features.TemplateCatalog},
		"tunnel on, catalog off": {features.TunnelTemplate},
		"both off":               {},
	} {
		t.Run(name, func(t *testing.T) {
			rig := withFlags(newTemplateRig(t), flags...)
			if slices.Contains(listedIDs(t, rig), tunnelID) {
				t.Fatal("listed while off")
			}
			if _, err := rig.svc.Get(context.Background(), tplProject, tunnelID, true); !errors.Is(err, ErrTemplateNotFound) {
				t.Fatalf("get: %v", err)
			}
			if _, err := rig.svc.Deploy(context.Background(), tplProject, tunnelID, "dev", developerWithToken); !errors.Is(err, ErrTemplateNotFound) {
				t.Fatalf("deploy: %v", err)
			}
			rig.expectNothingDone(t)
		})
	}
}

func TestTunnelTemplate_OnShowsItsInputWithoutAnyValue(t *testing.T) {
	rig := withFlags(newTemplateRig(t), features.TemplateCatalog, features.TunnelTemplate)
	if !slices.Contains(listedIDs(t, rig), tunnelID) {
		t.Fatal("not listed while on")
	}
	view, err := rig.svc.Get(context.Background(), tplProject, tunnelID, false)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(view.Inputs) != 1 || view.Inputs[0].Name != "TUNNEL_TOKEN" || view.NeedsPrivateNetwork || len(view.Fit.Refusals) != 0 {
		t.Fatalf("view %+v", view)
	}
	if env := view.Apps[0].Env[0]; env.Source != apptemplate.SourceInput || env.Value != "" {
		t.Fatalf("env view %+v", env)
	}
}

// On the Free plan a developer deploys it: one internal app, fenced, its token in the vault only.
func TestTunnelTemplate_DeploysOnFreeAsAFencedAppWithTheTokenInTheVault(t *testing.T) {
	rig := withFlags(newTemplateRig(t), features.TemplateCatalog, features.TunnelTemplate)
	result, err := rig.svc.Deploy(context.Background(), tplProject, tunnelID, "dev", developerWithToken)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if len(rig.apps.held) != 1 || result.PrivateNetworkTurnedOn || len(result.Credentials) != 0 || rig.log.count("network ") != 0 {
		t.Fatalf("result %+v, events %v", result, rig.log.all())
	}
	app := rig.apps.held[0]
	if !app.Internal || app.Port != 0 || app.Egress != apphost.EgressCloudflareTunnel || app.Tier != domain.Free {
		t.Fatalf("app %+v", app)
	}
	token := app.Env[0]
	if token.Kind != apphost.KindSecret || rig.vault.values[token.Secret.Path] != tunnelToken {
		t.Fatalf("the token must be the app's own secret: %+v", token)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", result, result, result), tunnelToken) {
		t.Fatal("the token was printed")
	}
}

func TestTunnelTemplate_ADeployWithoutItsTokenChangesNothing(t *testing.T) {
	rig := withFlags(newTemplateRig(t), features.TemplateCatalog, features.TunnelTemplate)
	_, err := rig.svc.Deploy(context.Background(), tplProject, tunnelID, "dev", TemplateDeployOptions{})
	if !errors.Is(err, apptemplate.ErrBadInput) || !strings.Contains(err.Error(), "TUNNEL_TOKEN is required") {
		t.Fatalf("want a missing-input refusal, got %v", err)
	}
	rig.expectNothingDone(t)
}

// A bad token is the caller's mistake and is answered as one even when the project has no room either.
func TestTunnelTemplate_ABadTokenIsRefusedBeforeTheRoomCheck(t *testing.T) {
	rig := withFlags(newTemplateRig(t), features.TemplateCatalog, features.TunnelTemplate)
	rig.deployer.admitErr = ErrAppCapacity
	_, err := rig.svc.Deploy(context.Background(), tplProject, tunnelID, "dev", TemplateDeployOptions{})
	if !errors.Is(err, apptemplate.ErrBadInput) {
		t.Fatalf("want the missing-token refusal before the capacity one, got %v", err)
	}
	rig.expectNothingDone(t)
}

// Without a vault the token has nowhere to go: refused before anything is made.
func TestTunnelTemplate_NoVaultIsRefused(t *testing.T) {
	rig := withFlags(newTemplateRig(t), features.TemplateCatalog, features.TunnelTemplate)
	rig.svc.deps.Secrets = nil
	_, err := rig.svc.Deploy(context.Background(), tplProject, tunnelID, "dev", developerWithToken)
	refusedWith(t, err, "no vault")
	rig.expectNothingDone(t)
}

// On a single host the same template deploys as an app with no route of its own.
func TestTunnelTemplate_SingleHostDeploysTheSameApp(t *testing.T) {
	rig := withFlags(newTemplateRig(t), features.TemplateCatalog, features.TunnelTemplate)
	rig.project.DeploymentMode = domain.ModeDocker
	rig.svc.deps.Network = nil
	if _, err := rig.svc.Deploy(context.Background(), tplProject, tunnelID, "dev", developerWithToken); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if app := rig.apps.held[0]; !app.Internal || app.Port != 0 || app.Egress != apphost.EgressCloudflareTunnel {
		t.Fatalf("app %+v", app)
	}
}
