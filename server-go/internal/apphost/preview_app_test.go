package apphost

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// testLabel is the 26 random characters a preview's name and address carry.
const testLabel = "abcdefghijklmnopqrstuvwxyz"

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
			literal("DATABASE_URL", "postgres://app:pw@db.example.test:5432/app"),
			literal("CACHE_ADDR", "redis://:hunter2@cache.example.test:6379"),
			literal("PUBLIC_API", "https://api.example.test/v1"),
			{Name: "DATABASE_URL", Kind: KindReference, Reference: &ReferenceTarget{SourceKind: SourceDatabase, SourceName: "main", Variable: "DATABASE_URL"}},
			{Name: "STRIPE", Kind: KindSecret, Secret: &SecretRef{Path: "projects/proj-abc/apps/app-1/stripe", Key: "v"}},
		},
	}
}

// EXC-660: a name or value filter never converges on what holds a credential, so a preview copies no variable at all.
func TestNewPreviewApp_CopiesNoVariableWhateverItIsCalled(t *testing.T) {
	parent := parentApp()
	for name, value := range map[string]string{"DB_PASS": "hunter2", "STRIPE_SK": "sk_live_abc", "AUTH": "Bearer abc", "DB_ADDR": "jdbc:postgresql://h/db?password=p"} {
		parent.Env = append(parent.Env, literal(name, value))
	}
	preview, err := NewPreviewApp(parent, "0123456789abcdef0123", testLabel)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Env == nil || len(preview.Env) != 0 {
		t.Fatalf("env = %+v, want an empty list", preview.Env)
	}
}

func TestNewPreviewApp_IsSmallAndNothingLikeItsParent(t *testing.T) {
	preview, err := NewPreviewApp(parentApp(), "0123456789abcdef0123", testLabel)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Tier != domain.Free || preview.Replicas != 1 {
		t.Errorf("tier %s replicas %d, want the smallest tier and one replica", preview.Tier, preview.Replicas)
	}
	if preview.Disk != nil || len(preview.InternalPorts) != 0 || len(preview.PreDeployCommand) != 0 || preview.AutoDeploy {
		t.Errorf("preview kept the parent's disk, internal ports, pre-deploy command or auto deploy: %+v", preview)
	}
	if preview.Port != 8080 || preview.HealthCheckPath != "/healthz" || preview.DeployTimeoutSeconds != 120 {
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
	preview, err := NewPreviewApp(parentApp(), "0123456789abcdef0123", testLabel)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Name != "pv-"+testLabel {
		t.Errorf("name = %q", preview.Name)
	}
	if err := ValidateName(preview.Name); err == nil {
		t.Error("a person can create an app with a preview's name")
	}
}

func TestNewPreviewApp_RefusesAPreviewOfAPreviewAndOfAServiceWithNoPage(t *testing.T) {
	internal := parentApp()
	internal.Internal, internal.Port = true, 0
	if _, err := NewPreviewApp(internal, "0123456789abcdef0123", testLabel); !errors.Is(err, ErrNoPreviewOfService) {
		t.Errorf("internal service: err = %v", err)
	}
	sibling := parentApp()
	sibling.PreviewOf = "app-0"
	if _, err := NewPreviewApp(sibling, "0123456789abcdef0123", testLabel); !errors.Is(err, ErrNoPreviewOfService) {
		t.Errorf("preview of a preview: err = %v", err)
	}
}

func TestValidate_APreviewNameMustBeThePreviewShape(t *testing.T) {
	preview, _ := NewPreviewApp(parentApp(), "0123456789abcdef0123", testLabel)
	preview.Name = "pv-" + strings.Repeat("z", 3)
	if err := preview.Validate(); err == nil {
		t.Error("a preview app took a name that is not the preview shape")
	}
	ordinary := parentApp()
	ordinary.Status = StatusCreated
	ordinary.Name = "pv-" + testLabel
	if err := ordinary.Validate(); err == nil {
		t.Error("an ordinary app took the reserved preview name")
	}
}

func TestNewPreviewApp_CopiesNoArgument(t *testing.T) {
	parent := parentApp()
	parent.Args = []string{"serve", "--password", "hunter2", "--db", "postgres://u:p@h/db"}
	preview, err := NewPreviewApp(parent, "0123456789abcdef0123", testLabel)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Args) != 0 {
		t.Errorf("args = %v: an argument reached a pull request's code", preview.Args)
	}
}

func TestRoute_AnswersAPreviewsOwnUnguessableAddress(t *testing.T) {
	preview, _ := NewPreviewApp(parentApp(), "0123456789abcdef0123", testLabel)
	host, err := Route{Domain: "apps.example.test"}.Hostname(preview.Name, "proj-abc")
	if err != nil || host != "pv-"+testLabel+"-abc.apps.example.test" {
		t.Fatalf("host = %q, %v", host, err)
	}
	if label, _, _ := strings.Cut(host, "."); strings.Contains(label[2:4], "--") || len(label) > 63 {
		t.Errorf("label %q is not an ordinary DNS label", label)
	}
}

func TestIsPreviewName_OnlyTheExactShape(t *testing.T) {
	for name, want := range map[string]bool{"pv-" + testLabel: true, "pv-abc": false, "pv-" + testLabel + "x": false, "pv-" + strings.ToUpper(testLabel): false, "web": false} {
		if got := IsPreviewName(name); got != want {
			t.Errorf("IsPreviewName(%q) = %v", name, got)
		}
	}
	if err := ValidateName("pv-abc"); err != nil {
		t.Errorf("an ordinary name that starts with pv-: %v", err)
	}
}
