package k8s

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	testAuthority    = "-----BEGIN CERTIFICATE-----\nYXV0aG9yaXR5\n-----END CERTIFICATE-----\n"
	wantDatabaseFile = "/.excalibase/db-ca.crt"
	companyFile      = "/certs/company.pem"
	secondDatabase   = "orders"
)

// caResolver also answers the authorities, and records which databases it was asked about.
type caResolver struct {
	*fakeResolver
	authorities string
	err         error
	asked       []string
}

func (r *caResolver) DatabaseCAs(_ string, databases []string) ([]byte, error) {
	r.asked = append(r.asked, databases...)
	return []byte(r.authorities), r.err
}

func (r *caResolver) ResolveShared(string, string) (string, error) { return companyFile, nil }

func newCAResolver() *caResolver {
	return &caResolver{fakeResolver: newResolver(), authorities: testAuthority}
}

func withDatabaseCA(edit func(*AppRenderOptions)) AppRenderOptions {
	opts := testRenderOptions
	opts.DatabaseCA = &DatabaseCAOptions{}
	if edit != nil {
		edit(&opts)
	}
	return opts
}

func renderWithCA(t *testing.T, app *apphost.App, resolver Resolver, opts AppRenderOptions) *AppWorkload {
	t.Helper()
	workload, err := RenderAppWorkload(testNamespace, app, resolver, opts)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return workload
}

func renderedPod(workload *AppWorkload) corev1.PodSpec { return workload.Deployment.Spec.Template.Spec }

func databaseVolume(pod corev1.PodSpec) *corev1.SecretVolumeSource {
	for _, mount := range pod.Containers[0].VolumeMounts {
		if mount.MountPath != "/.excalibase" {
			continue
		}
		for _, volume := range pod.Volumes {
			if volume.Name == mount.Name && mount.ReadOnly {
				return volume.Secret
			}
		}
	}
	return nil
}

func nodeVariable(pod corev1.PodSpec) []string {
	values := []string{}
	for _, variable := range pod.Containers[0].Env {
		if variable.Name == "NODE_EXTRA_CA_CERTS" {
			values = append(values, variable.Value)
		}
	}
	return values
}

func sameJSON(t *testing.T, got, want any) bool {
	t.Helper()
	a, errA := json.Marshal(got)
	b, errB := json.Marshal(want)
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	return string(a) == string(b)
}

func TestAnAppWithADatabaseGetsItsAuthorityAsAFileNodeReads(t *testing.T) {
	resolver := newCAResolver()
	workload := renderWithCA(t, fullApp(), resolver, withDatabaseCA(nil))
	pod := renderedPod(workload)
	if got := nodeVariable(pod); !slices.Equal(got, []string{wantDatabaseFile}) {
		t.Errorf("NODE_EXTRA_CA_CERTS = %v, want the file", got)
	}
	volume := databaseVolume(pod)
	if volume == nil || volume.SecretName != workload.EnvSecret.Name || len(volume.Items) != 1 || volume.Items[0].Path != "db-ca.crt" {
		t.Fatalf("volume %+v: want that one key of the app's env Secret, read-only", volume)
	}
	if got := string(workload.EnvSecret.Data[volume.Items[0].Key]); got != testAuthority {
		t.Errorf("the file holds %q", got)
	}
	// An older server writes the Secret without the key; the pods of this version must still start.
	if volume.Optional == nil || !*volume.Optional {
		t.Error("the file must be optional")
	}
	if volume.DefaultMode == nil || *volume.DefaultMode != 0o444 {
		t.Error("an app that is not root must be able to read the file")
	}
	if got := string(workload.EnvSecret.Data["DATABASE_URL"]); got != testDatabaseURL {
		t.Errorf("DATABASE_URL changed to %q", got)
	}
	if !slices.Equal(resolver.asked, []string{"proj-abc"}) {
		t.Errorf("asked about %v, want the named database once", resolver.asked)
	}
}

func TestTheAppsOwnNodeAuthoritiesAreKept(t *testing.T) {
	shared := "${{ shared.CERTS }}"
	variable := func(edit func(*apphost.App, *apphost.EnvVar)) func(*apphost.App, *AppRenderOptions) {
		return func(app *apphost.App, _ *AppRenderOptions) {
			own := apphost.EnvVar{Name: "NODE_EXTRA_CA_CERTS"}
			edit(app, &own)
			app.Env = append(app.Env, own)
		}
	}
	for name, edit := range map[string]func(*apphost.App, *AppRenderOptions){
		"a value": variable(func(_ *apphost.App, v *apphost.EnvVar) { v.Kind, v.Value = apphost.KindLiteral, literal(companyFile) }),
		"a secret": variable(func(app *apphost.App, v *apphost.EnvVar) {
			v.Kind, v.Secret = apphost.KindSecret, ownSecret(app, v.Name)
		}),
		"a shared variable": variable(func(_ *apphost.App, v *apphost.EnvVar) { v.Kind, v.Value = apphost.KindLiteral, &shared }),
		"the image": func(_ *apphost.App, opts *AppRenderOptions) {
			opts.DatabaseCA.ImageEnv = []string{"NODE_EXTRA_CA_CERTS", "PATH"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			app, opts := fullApp(), withDatabaseCA(nil)
			edit(app, &opts)
			workload := renderWithCA(t, app, newCAResolver(), opts)
			if slices.Contains(nodeVariable(renderedPod(workload)), wantDatabaseFile) {
				t.Error("the app's own setting was replaced")
			}
			if databaseVolume(renderedPod(workload)) == nil {
				t.Error("the file itself may stay, so the app can use it")
			}
		})
	}
}

// Everything that gets no authority is rendered exactly as it was before there was one.
func TestWithoutAnAuthorityTheWorkloadIsUnchanged(t *testing.T) {
	none := newCAResolver()
	none.authorities = ""
	broken := newCAResolver()
	broken.err = errors.New("the cluster does not answer")
	preview := minimalApp()
	preview.Name, preview.PreviewOf = previewTestName, "app-parent"
	for name, c := range map[string]struct {
		app      *apphost.App
		resolver Resolver
		opts     AppRenderOptions
	}{
		"no database":                     {minimalApp(), newCAResolver(), withDatabaseCA(nil)},
		"a preview without the database":  {preview, newCAResolver(), withDatabaseCA(nil)},
		"a database without an authority": {fullApp(), none, withDatabaseCA(nil)},
		"not asked for":                   {fullApp(), newCAResolver(), testRenderOptions},
		"a resolver that knows none":      {fullApp(), newResolver(), withDatabaseCA(nil)},
		"optional and unreadable":         {fullApp(), broken, withDatabaseCA(func(o *AppRenderOptions) { o.DatabaseCA.Optional = true })},
	} {
		t.Run(name, func(t *testing.T) {
			got := renderWithCA(t, c.app, c.resolver, c.opts)
			want := renderWithCA(t, c.app, newResolver(), testRenderOptions)
			if !sameJSON(t, got.Deployment, want.Deployment) || !sameJSON(t, got.EnvSecret, want.EnvSecret) {
				t.Error("the workload changed")
			}
		})
	}
	if _, err := RenderAppWorkload(testNamespace, fullApp(), broken, withDatabaseCA(nil)); !errors.Is(err, ErrRenderApp) {
		t.Errorf("a deploy that cannot read the authority: %v, want a refusal", err)
	}
}

func TestTheAuthoritiesOfEveryNamedDatabaseAreAskedForOnce(t *testing.T) {
	app := fullApp()
	app.Env = append(app.Env, apphost.EnvVar{Name: "ORDERS_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{
		SourceKind: apphost.SourceDatabase, SourceName: secondDatabase, Variable: "DATABASE_URL"}})
	resolver := newCAResolver()
	renderWithCA(t, app, resolver, withDatabaseCA(nil))
	if !slices.Equal(resolver.asked, []string{"proj-abc", secondDatabase}) {
		t.Errorf("asked about %v", resolver.asked)
	}
}

// A preview's address is a secret of its own, so its database is the project's.
func TestAPreviewThatReadsTheDatabaseGetsTheProjectsAuthority(t *testing.T) {
	app := minimalApp()
	app.Name, app.PreviewOf, app.PreviewDatabase = previewTestName, "app-parent", true
	resolver := newCAResolver()
	workload := renderWithCA(t, app, resolver, withDatabaseCA(nil))
	if !slices.Equal(resolver.asked, []string{""}) || databaseVolume(renderedPod(workload)) == nil {
		t.Errorf("asked about %q, volume %v", resolver.asked, databaseVolume(renderedPod(workload)))
	}
}

func TestAnImageVolumeAtTheFilesPlaceWins(t *testing.T) {
	workload := renderWithCA(t, fullApp(), newCAResolver(), withDatabaseCA(func(o *AppRenderOptions) { o.ImageVolumes = []string{"/.excalibase/data"} }))
	if databaseVolume(renderedPod(workload)) != nil || len(nodeVariable(renderedPod(workload))) != 0 {
		t.Error("two mounts at one place: the cluster refuses the pod")
	}
}

// assertReadsOnly fails when the pod names a Secret that is not written beside it: such a pod never starts.
func assertReadsOnly(t *testing.T, pod corev1.PodSpec, secret string) {
	t.Helper()
	for _, variable := range pod.Containers[0].Env {
		if variable.ValueFrom != nil && variable.ValueFrom.SecretKeyRef.Name != secret {
			t.Errorf("variable %s reads Secret %s, want %s", variable.Name, variable.ValueFrom.SecretKeyRef.Name, secret)
		}
	}
	volume := databaseVolume(pod)
	if volume == nil || volume.SecretName != secret {
		t.Errorf("the file comes from %+v, want Secret %s", volume, secret)
	}
}

func TestThePreDeployRunAndTheSecondSlotReadTheFileFromTheirOwnSecret(t *testing.T) {
	app := fullApp()
	app.PreDeployCommand = []string{"migrate"}
	oneOff, err := RenderPreDeploy(testNamespace, app, newCAResolver(), withDatabaseCA(nil))
	if err != nil {
		t.Fatal(err)
	}
	job, env, _, err := preDeployJob(testNamespace, oneOff, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	assertReadsOnly(t, job.Spec.Template.Spec, env.Name)
	assertReadsOnly(t, renderedPod(oneOff), AppEnvSecretName(app.Name))
	if string(env.Data[databaseVolume(renderedPod(oneOff)).Items[0].Key]) != testAuthority {
		t.Error("the run's own Secret lacks the authority")
	}

	blue := renderWithCA(t, app, newCAResolver(), withDatabaseCA(nil))
	green, err := blue.IntoSlot(SlotGreen)
	if err != nil {
		t.Fatal(err)
	}
	assertReadsOnly(t, renderedPod(green), green.EnvSecret.Name)
	assertReadsOnly(t, renderedPod(blue), blue.EnvSecret.Name)
	if green.EnvSecret.Name == blue.EnvSecret.Name {
		t.Error("both slots share one Secret")
	}
}

func TestTheFilesKeyCannotBeAVariable(t *testing.T) {
	app := minimalApp()
	app.Env = []apphost.EnvVar{{Name: databaseCAKey, Kind: apphost.KindLiteral, Value: literal("x")}}
	if err := app.Validate(); err == nil || !strings.Contains(err.Error(), databaseCAKey) {
		t.Errorf("a variable named like the file's key: %v", err)
	}
}
