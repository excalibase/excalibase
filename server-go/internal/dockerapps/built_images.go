package dockerapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A git-built image (EXC-677) is never pulled on a single host: the engine cannot reach the platform's registry,
// and must never pull from an address a customer could control. Provisioning reads it from the registry by digest,
// loads it through the engine proxy with no name, and the app's containers run it by the id the load reported.

// ErrBuiltImagesNeedDocker refuses a built image on Podman: its load answers and image ids are not the ones the
// engine proxy checks, so it is refused by name rather than loaded unchecked.
var ErrBuiltImagesNeedDocker = domain.Say("running an image the platform built from git needs Docker on this host; " +
	"on Podman the build still runs and its image is kept, but it cannot be loaded into the engine yet")

// imageID is the only form a built image runs by: the id its load reported.
var imageID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// containerdSnapshotter is the driver type /info reports on Docker's containerd image store, where an image's id
// is its manifest's digest; on the engine's own store it is its config's.
const containerdSnapshotter = "io.containerd.snapshotter.v1"

// BuiltImage is one built image as read from the registry: its verified manifest and config digests, and the
// writer of the OCI layout to load; dockerManifest adds the no-name manifest.json Docker's own store loads from.
type BuiltImage struct {
	Manifest, Config string
	Write            func(ctx context.Context, w io.Writer, dockerManifest bool) error
}

// BuiltImages are the platform's registry of built images as a single host loads from it.
type BuiltImages interface {
	// Names answers whether image is on the platform's registry.
	Names(image string) bool
	// Open reads the project's built image by digest; any other image is refused.
	Open(ctx context.Context, projectID, image string) (BuiltImage, error)
}

// UseBuiltImages lets the runtime run the platform's git-built images; set once at start, before any deploy.
func (r *Runtime) UseBuiltImages(built BuiltImages) {
	r.built = built
}

// imageToRun makes the deploy's image present in the engine: a pull with the project's credential, or, for a
// built image, a load that answers the id the containers then run by.
func (r *Runtime) imageToRun(ctx context.Context, spec containerSpec) (containerSpec, error) {
	if r.built == nil || !r.built.Names(spec.Image) {
		return spec, r.pullImage(ctx, spec.Image, spec.Pull)
	}
	podman, err := IsPodman(ctx, r.engine)
	if err != nil {
		return spec, err
	}
	if podman {
		return spec, ErrBuiltImagesNeedDocker
	}
	built, err := r.built.Open(ctx, spec.Project, spec.Image)
	if err != nil {
		return spec, fmt.Errorf("read the built image %s: %w", spec.Image, err)
	}
	id, err := r.loadBuilt(ctx, built)
	if err != nil {
		return spec, fmt.Errorf("load the built image %s: %w", spec.Image, err)
	}
	loaded := spec
	loaded.Image, loaded.Pull = id, nil
	return loaded, nil
}

// loadBuilt streams the archive into the engine and answers the id it loaded, which must be the one the
// verified digests give: the manifest's on the containerd store, the config's otherwise. An image the engine
// already holds by that id is not streamed again.
func (r *Runtime) loadBuilt(ctx context.Context, built BuiltImage) (string, error) {
	want, containerdStore, err := r.builtImageID(ctx, built)
	if err != nil {
		return "", err
	}
	if held, err := r.engine.ImageInspect(ctx, want); err == nil && held.ID == want {
		return want, nil
	}
	reader, writer := io.Pipe()
	written := make(chan error, 1)
	go func() {
		err := built.Write(ctx, writer, !containerdStore)
		_ = writer.CloseWithError(err)
		written <- err
	}()
	answer, loadErr := r.readLoad(ctx, reader)
	_ = reader.CloseWithError(io.ErrClosedPipe)
	if err := <-written; err != nil && !errors.Is(err, io.ErrClosedPipe) {
		return "", err
	}
	if loadErr != nil {
		return "", loadErr
	}
	id, err := loadedID(answer)
	if err != nil {
		return "", err
	}
	if id != want {
		return "", fmt.Errorf("the engine loaded %s, not %s", id, want)
	}
	return id, nil
}

// builtImageID answers the id the engine gives the built image, and whether its store is containerd's.
func (r *Runtime) builtImageID(ctx context.Context, built BuiltImage) (string, bool, error) {
	info, err := r.engine.Info(ctx)
	if err != nil {
		return "", false, fmt.Errorf("read the engine's image store: %w", err)
	}
	want, containerdStore := built.Config, false
	for _, pair := range info.DriverStatus {
		if pair[0] == "driver-type" && pair[1] == containerdSnapshotter {
			want, containerdStore = built.Manifest, true
		}
	}
	if !imageID.MatchString(want) {
		return "", false, fmt.Errorf("a built image runs by its id, not %q", want)
	}
	return want, containerdStore, nil
}

func (r *Runtime) readLoad(ctx context.Context, archive io.Reader) ([]byte, error) {
	resp, err := r.engine.ImageLoad(ctx, archive, client.ImageLoadWithQuiet(true))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 64<<10))
}

// loadedID reads a quiet load's answer: exactly one image, by id.
func loadedID(answer []byte) (string, error) {
	decoder := json.NewDecoder(strings.NewReader(string(answer)))
	var ids []string
	for decoder.More() {
		var message struct {
			Stream string `json:"stream"`
			Error  string `json:"error"`
		}
		if err := decoder.Decode(&message); err != nil {
			return "", fmt.Errorf("read the engine's answer to the load: %w", err)
		}
		if message.Error != "" {
			return "", fmt.Errorf("the engine refused the load: %s", message.Error)
		}
		if id, ok := strings.CutPrefix(strings.TrimSpace(message.Stream), "Loaded image ID: "); ok {
			ids = append(ids, id)
		}
	}
	if len(ids) != 1 || !imageID.MatchString(ids[0]) {
		return "", fmt.Errorf("the engine did not report one image loaded by id: %q", strings.TrimSpace(string(answer)))
	}
	return ids[0], nil
}

// refuseBuiltByName keeps a built image from running by its registry name, tag or digest: only the id a load
// reported is the image provisioning checked.
func (r *Runtime) refuseBuiltByName(image string) error {
	if r.built != nil && r.built.Names(image) {
		return fmt.Errorf("the built image %s runs by the id its load reported, never by name", image)
	}
	return nil
}
