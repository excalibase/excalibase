package dockerapps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const builtHost = "registry.excalibase.internal"

// builtLoads is the fake engine's image store and loads: driverStatus is what Info lists, loadReply answers a
// load, loadedID is the image a load adds, and loads holds every archive the engine read.
type builtLoads struct {
	driverStatus [][2]string
	loadReply    string
	loadedID     string
	loads        [][]byte
	// inspectAs, when set, is the id every image inspect answers.
	inspectAs string
}

func (f *fakeEngine) ImageLoad(_ context.Context, input io.Reader, _ ...client.ImageLoadOption) (image.LoadResponse, error) {
	archive, err := io.ReadAll(input)
	if err != nil {
		// The engine sees only that the stream broke, not why.
		return image.LoadResponse{}, errors.New("Error response from daemon: unexpected EOF")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads = append(f.loads, archive)
	if f.loadedID != "" {
		f.pulled = append(f.pulled, f.loadedID)
	}
	return image.LoadResponse{Body: io.NopCloser(strings.NewReader(f.loadReply)), JSON: true}, nil
}

// inspectedID is the id an image inspect answers: inspectAs when set, otherwise the ref asked for.
func (b *builtLoads) inspectedID(ref string) string {
	if b.inspectAs != "" {
		return b.inspectAs
	}
	return ref
}

func digestOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

var (
	builtManifest = digestOf("manifest")
	builtConfig   = digestOf("config")
	builtRef      = builtHost + "/" + testProject + "/web@" + builtManifest
)

// fakeBuilt is the registry of built images: one image, written as a fixed archive.
type fakeBuilt struct {
	writeErr error
	opened   []string
	// dockerManifest is what the last Write was asked: whether the archive carries manifest.json.
	dockerManifest bool
}

func (f *fakeBuilt) Names(image string) bool { return strings.HasPrefix(image, builtHost+"/") }

func (f *fakeBuilt) Open(_ context.Context, projectID, image string) (BuiltImage, error) {
	if projectID != testProject || image != builtRef {
		return BuiltImage{}, errors.New("not this project's built image")
	}
	f.opened = append(f.opened, image)
	return BuiltImage{Manifest: builtManifest, Config: builtConfig, Write: func(_ context.Context, w io.Writer, dockerManifest bool) error {
		f.dockerManifest = dockerManifest
		if _, err := io.WriteString(w, "the archive"); err != nil {
			return err
		}
		return f.writeErr
	}}, nil
}

func deployBuilt(t *testing.T, h *harness) error {
	t.Helper()
	app := freeApp()
	app.Image = builtRef
	workload, err := k8s.RenderAppWorkload(testDB, app, stubResolver{}, renderOptions())
	if err != nil {
		t.Fatal(err)
	}
	return h.rt.ApplyAppWorkload(context.Background(), testDB, workload)
}

func loadReply(id string) string { return fmt.Sprintf(`{"stream":"Loaded image ID: %s\n"}`, id) + "\n" }

// builtStore is an engine image store and the id it gives the built image.
type builtStore struct {
	name   string
	status [][2]string
	id     string
}

func TestABuiltImageIsLoadedAndRunsByItsIDUnderTheSameSandbox(t *testing.T) {
	for _, store := range []builtStore{
		{"the engine's own store", nil, builtConfig},
		{"the containerd store", [][2]string{{"driver-type", containerdSnapshotter}}, builtManifest},
	} {
		t.Run(store.name, func(t *testing.T) { runsBuiltByID(t, store) })
	}
}

func runsBuiltByID(t *testing.T, store builtStore) {
	t.Helper()
	h := newHarness(t, nil)
	built := &fakeBuilt{}
	h.rt.UseBuiltImages(built)
	h.engine.driverStatus, h.engine.loadReply, h.engine.loadedID = store.status, loadReply(store.id), store.id
	if err := deployBuilt(t, h); err != nil {
		t.Fatal(err)
	}
	if len(h.engine.loads) != 1 || string(h.engine.loads[0]) != "the archive" || len(built.opened) != 1 {
		t.Fatalf("loads %q opened %v", h.engine.loads, built.opened)
	}
	// Docker's own store loads only from manifest.json; the containerd store must not be handed one.
	if built.dockerManifest != (store.status == nil) {
		t.Fatalf("the archive for %s carried manifest.json: %v", store.name, built.dockerManifest)
	}
	if slices.ContainsFunc(h.engine.pulled, func(ref string) bool { return strings.HasPrefix(ref, builtHost) }) {
		t.Fatalf("the engine was asked to pull from the registry of built images: %v", h.engine.pulled)
	}
	apps := h.engine.appContainers("app-01")
	if len(apps) != 1 || apps[0].config.Image != store.id {
		t.Fatalf("app containers %+v, want one running %s", apps, store.id)
	}
	host := apps[0].host
	if host.Runtime != "runsc" || host.Privileged || !slices.Contains(host.SecurityOpt, "no-new-privileges") ||
		string(host.NetworkMode) != testNet || host.Memory != 256<<20 || len(host.CapAdd) != 0 {
		t.Fatalf("a built image's container lost a restriction: %+v", host)
	}
}

func TestABuiltImageIsRefusedWhenItsLoadIsNotTheVerifiedImage(t *testing.T) {
	// The engine holds each image it reports, so only the runtime's own check keeps it from running.
	for name, tc := range map[string]struct {
		reply    string
		writeErr error
	}{
		"another id":                    {loadReply(digestOf("a platform image")), nil},
		"the manifest on its own store": {loadReply(builtManifest), nil},
		"a name":                        {`{"stream":"Loaded image: excalibase/provisioning:1.8.3\n"}`, nil},
		"a blob that failed its digest": {loadReply(builtConfig), errors.New("blob does not hash to its digest")},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.rt.UseBuiltImages(&fakeBuilt{writeErr: tc.writeErr})
			h.engine.loadReply = tc.reply
			if id, err := loadedID([]byte(tc.reply)); err == nil {
				h.engine.loadedID = id
			}
			err := deployBuilt(t, h)
			if err == nil {
				t.Fatal("the deploy ran an image the load did not verify")
			}
			if tc.writeErr != nil && !strings.Contains(err.Error(), tc.writeErr.Error()) {
				t.Errorf("err = %v, want the archive's own failure", err)
			}
			if len(h.engine.appContainers("app-01")) != 0 {
				t.Fatal("a container was created")
			}
		})
	}
}

func TestABuiltImageNeverRunsByName(t *testing.T) {
	h := newHarness(t, nil)
	h.rt.UseBuiltImages(&fakeBuilt{})
	h.engine.pulled = append(h.engine.pulled, builtRef)
	spec := containerSpec{Project: testProject, AppID: "app-01", AppName: "web", DeployID: "dep-1", Image: builtRef}
	if _, err := h.rt.createAppContainer(context.Background(), spec, 0); err == nil || !strings.Contains(err.Error(), "never by name") {
		t.Fatalf("a create by the registry name: %v", err)
	}
	if _, err := h.rt.createPreDeploy(context.Background(), spec, 0); err == nil || !strings.Contains(err.Error(), "never by name") {
		t.Fatalf("a pre-deploy by the registry name: %v", err)
	}
}

func TestABuiltImageOnPodmanIsRefusedByName(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.podman = true
	h.rt.UseBuiltImages(&fakeBuilt{})
	if err := deployBuilt(t, h); !errors.Is(err, ErrBuiltImagesNeedDocker) {
		t.Fatalf("err = %v, want ErrBuiltImagesNeedDocker", err)
	}
	if len(h.engine.loads) != 0 {
		t.Fatal("Podman was asked to load")
	}
}

func TestABuiltImageTheEngineAlreadyHoldsByIDIsNotLoadedAgain(t *testing.T) {
	h := newHarness(t, nil)
	built := &fakeBuilt{}
	h.rt.UseBuiltImages(built)
	h.engine.pulled = append(h.engine.pulled, builtConfig)
	h.engine.loadReply = loadReply(builtConfig)
	if err := deployBuilt(t, h); err != nil {
		t.Fatal(err)
	}
	apps := h.engine.appContainers("app-01")
	if len(h.engine.loads) != 0 || len(apps) != 1 || apps[0].config.Image != builtConfig {
		t.Fatalf("loads %d, containers %+v; want none, one running %s", len(h.engine.loads), apps, builtConfig)
	}
}

func TestABuiltImageIsLoadedWhenTheEngineAnswersItsIDWithAnotherImage(t *testing.T) {
	h := newHarness(t, nil)
	h.rt.UseBuiltImages(&fakeBuilt{})
	// The engine resolves the id to an image of another id, so it does not hold the verified one.
	h.engine.inspectAs = digestOf("another image")
	h.engine.pulled = append(h.engine.pulled, builtConfig)
	h.engine.loadReply, h.engine.loadedID = loadReply(builtConfig), builtConfig
	if err := deployBuilt(t, h); err != nil {
		t.Fatal(err)
	}
	if len(h.engine.loads) != 1 {
		t.Fatalf("loads %d, want the verified image loaded once", len(h.engine.loads))
	}
}
