package apphost

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func literal(name, value string) EnvVar {
	return EnvVar{Name: name, Kind: KindLiteral, Value: &value}
}

func parentApp() *App {
	return &App{
		ID: "app-1", ProjectID: "proj-abc", Name: "web", Image: "registry.test/acme/web:1", Port: 8080, HealthCheckPath: "/healthz",
		Args: []string{"serve"}, PreDeployCommand: []string{"migrate"}, DeployTimeoutSeconds: 120, Replicas: 3, Tier: domain.Enterprise,
		Disk: &AppDisk{Size: "1Gi", MountPath: "/data"}, AutoDeploy: true,
		InternalPorts: []InternalPort{{Port: 5432}},
		Env: []EnvVar{
			literal("LOG_LEVEL", "debug"),
			literal("API_KEY", "sk-live"),
			{Name: "DATABASE_URL", Kind: KindReference, Reference: &ReferenceTarget{SourceKind: SourceDatabase, SourceName: "main", Variable: "DATABASE_URL"}},
			{Name: "STRIPE", Kind: KindSecret, Secret: &SecretRef{Path: "projects/proj-abc/apps/app-1/stripe", Key: "v"}},
		},
	}
}

func TestNewPreviewApp_CarriesNoSecretNorDatabaseEnv(t *testing.T) {
	preview, err := NewPreviewApp(parentApp(), "0123456789abcdef0123")
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Env) != 1 || preview.Env[0].Name != "LOG_LEVEL" || preview.Env[0].Kind != KindLiteral {
		t.Fatalf("env = %+v, want only the LOG_LEVEL literal", preview.Env)
	}
}

func TestNewPreviewApp_IsSmallAndNothingLikeItsParent(t *testing.T) {
	preview, err := NewPreviewApp(parentApp(), "0123456789abcdef0123")
	if err != nil {
		t.Fatal(err)
	}
	if preview.Tier != domain.Free || preview.Replicas != 1 {
		t.Errorf("tier %s replicas %d, want the smallest tier and one replica", preview.Tier, preview.Replicas)
	}
	if preview.Disk != nil || len(preview.InternalPorts) != 0 || len(preview.PreDeployCommand) != 0 || preview.AutoDeploy {
		t.Errorf("preview kept the parent's disk, internal ports, pre-deploy command or auto deploy: %+v", preview)
	}
	if preview.Port != 8080 || preview.HealthCheckPath != "/healthz" || preview.DeployTimeoutSeconds != 120 || len(preview.Args) != 1 {
		t.Errorf("preview lost how the parent starts: %+v", preview)
	}
	if preview.PreviewOf != "app-1" || preview.ProjectID != "proj-abc" || preview.Status != StatusCreated {
		t.Errorf("preview identity: %+v", preview)
	}
	if err := preview.Validate(); err != nil {
		t.Errorf("the preview app must be valid: %v", err)
	}
}

func TestNewPreviewApp_NameIsReservedAndDerivedFromTheID(t *testing.T) {
	preview, err := NewPreviewApp(parentApp(), "0123456789abcdef0123")
	if err != nil {
		t.Fatal(err)
	}
	if preview.Name != "pv--0123456789ab" {
		t.Errorf("name = %q", preview.Name)
	}
	if err := ValidateName(preview.Name); err == nil {
		t.Error("a person can create an app with a preview's name")
	}
}

func TestNewPreviewApp_RefusesAPreviewOfAPreviewAndOfAServiceWithNoPage(t *testing.T) {
	internal := parentApp()
	internal.Internal, internal.Port = true, 0
	if _, err := NewPreviewApp(internal, "0123456789abcdef0123"); !errors.Is(err, ErrNoPreviewOfService) {
		t.Errorf("internal service: err = %v", err)
	}
	sibling := parentApp()
	sibling.PreviewOf = "app-0"
	if _, err := NewPreviewApp(sibling, "0123456789abcdef0123"); !errors.Is(err, ErrNoPreviewOfService) {
		t.Errorf("preview of a preview: err = %v", err)
	}
}

func TestValidate_APreviewNameMustBeThePreviewShape(t *testing.T) {
	preview, _ := NewPreviewApp(parentApp(), "0123456789abcdef0123")
	preview.Name = "pv--" + strings.Repeat("z", 3)
	if err := preview.Validate(); err == nil {
		t.Error("a preview app took a name that is not the preview shape")
	}
	ordinary := parentApp()
	ordinary.Status = StatusCreated
	ordinary.Name = "pv--0123456789ab"
	if err := ordinary.Validate(); err == nil {
		t.Error("an ordinary app took the reserved preview name")
	}
}
