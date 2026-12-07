package appregistry

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	godigest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// A git-built image reaches a single host's engine as a load, never a pull (EXC-677): the engine cannot reach the
// registry, and must never pull from an address a customer could control. Provisioning reads the image from the
// registry by digest, checks every blob against its digest, and writes the OCI layout the engine proxy admits:
// oci-layout, an index.json with the one manifest and no name, then the manifest, the config and the layers.

// ErrNotBuiltImage refuses a reference that is not one of the project's built images, by digest.
var ErrNotBuiltImage = errors.New("not one of this project's built images by digest")

// BuiltImage is one platform-built image for one platform, read from the registry by digest.
type BuiltImage struct {
	client     *Client
	repository string
	manifest   []byte
	// Manifest is the single-platform manifest the archive names; Config is its config. Both are verified digests.
	Manifest ocispec.Descriptor
	Config   ocispec.Descriptor
	Layers   []ocispec.Descriptor
}

// ParseBuilt reads an image the internal registry names as <host>/<project>/<app>@sha256:..., owned by projectID.
func (in *Internal) ParseBuilt(image, projectID string) (repository, digest string, err error) {
	if !in.Names(image) {
		return "", "", ErrNotBuiltImage
	}
	name, digest, found := strings.Cut(image, "@")
	_, repository, slash := strings.Cut(name, "/")
	if !found || !slash || !digestPattern.MatchString(digest) || !OwnedBy(repository, projectID) {
		return "", "", ErrNotBuiltImage
	}
	return repository, digest, nil
}

// ResolveBuilt reads the image at digest in repository for platform (os/arch): the manifest itself, or the one
// manifest an index names for that platform. Every manifest read must hash to the digest it was asked by.
func (c *Client) ResolveBuilt(ctx context.Context, repository, digest, platform string) (*BuiltImage, error) {
	if _, _, ok := SplitRepository(repository); !ok || !digestPattern.MatchString(digest) {
		return nil, ErrNotBuiltImage
	}
	grant := pullGrant(repository)
	body, desc, err := c.verifiedManifest(ctx, repository, digest, grant)
	if err != nil {
		return nil, err
	}
	if indexTypes[desc.MediaType] {
		child, err := pickPlatform(body, platform)
		if err != nil {
			return nil, err
		}
		if body, desc, err = c.verifiedManifest(ctx, repository, string(child.Digest), grant); err != nil {
			return nil, err
		}
	}
	if !manifestTypes[desc.MediaType] {
		return nil, fmt.Errorf("built image %s@%s is a %q, not an image manifest", repository, digest, desc.MediaType)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(body, &manifest); err != nil || manifest.SchemaVersion != 2 || !digestPattern.MatchString(string(manifest.Config.Digest)) {
		return nil, fmt.Errorf("built image %s@%s has no config by digest", repository, digest)
	}
	for _, blob := range append([]ocispec.Descriptor{manifest.Config}, manifest.Layers...) {
		if !digestPattern.MatchString(string(blob.Digest)) || blob.Size < 0 || len(blob.URLs) > 0 {
			return nil, fmt.Errorf("built image %s@%s names a blob outside the registry", repository, digest)
		}
	}
	return &BuiltImage{client: c, repository: repository, manifest: body, Manifest: desc, Config: manifest.Config, Layers: manifest.Layers}, nil
}

// verifiedManifest reads a manifest or index by digest; bytes that hash to anything else are refused.
func (c *Client) verifiedManifest(ctx context.Context, repository, digest string, grant Grant) ([]byte, ocispec.Descriptor, error) {
	body, sum, err := c.manifest(ctx, repository, digest, grant)
	if err != nil {
		return nil, ocispec.Descriptor{}, err
	}
	if sum != digest {
		return nil, ocispec.Descriptor{}, fmt.Errorf("the registry answered %s@%s with bytes that hash to %s", repository, digest, sum)
	}
	var head struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		return nil, ocispec.Descriptor{}, fmt.Errorf("read %s@%s: %w", repository, digest, err)
	}
	return body, ocispec.Descriptor{MediaType: head.MediaType, Digest: godigest.Digest(digest), Size: int64(len(body))}, nil
}

// pickPlatform is the one manifest an index names for platform; attestations (unknown/unknown) never match.
func pickPlatform(body []byte, platform string) (ocispec.Descriptor, error) {
	var index ocispec.Index
	if err := json.Unmarshal(body, &index); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("read the built image's index: %w", err)
	}
	wantOS, wantArch, _ := strings.Cut(platform, "/")
	var found []ocispec.Descriptor
	for _, child := range index.Manifests {
		if child.Platform != nil && child.Platform.OS == wantOS && child.Platform.Architecture == wantArch && manifestTypes[child.MediaType] {
			found = append(found, child)
		}
	}
	if len(found) != 1 {
		return ocispec.Descriptor{}, fmt.Errorf("the built image holds %d manifests for %s, not one", len(found), platform)
	}
	return found[0], nil
}

// WriteArchive writes the image as an OCI layout tar that names nothing, with a no-name manifest.json after the
// blobs when dockerManifest asks for it. A layer whose bytes do not hash to its digest fails the write part-way,
// which fails the engine's load with it.
func (b *BuiltImage) WriteArchive(ctx context.Context, w io.Writer, dockerManifest bool) error {
	tw := tar.NewWriter(w)
	index := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{{MediaType: b.Manifest.MediaType, Digest: b.Manifest.Digest, Size: b.Manifest.Size}}}
	index.SchemaVersion = 2
	indexJSON, err := json.Marshal(index)
	if err != nil {
		return err
	}
	for _, file := range []struct {
		name string
		body []byte
	}{{ocispec.ImageLayoutFile, []byte(`{"imageLayoutVersion":"` + ocispec.ImageLayoutVersion + `"}`)}, {ocispec.ImageIndexFile, indexJSON},
		{blobEntry(b.Manifest), b.manifest}} {
		if err := writeFile(tw, file.name, file.body); err != nil {
			return err
		}
	}
	written := map[string]bool{string(b.Manifest.Digest): true}
	for _, blob := range append([]ocispec.Descriptor{b.Config}, b.Layers...) {
		if written[string(blob.Digest)] {
			continue
		}
		written[string(blob.Digest)] = true
		if err := b.copyBlob(ctx, tw, blob); err != nil {
			return err
		}
	}
	if dockerManifest {
		if err := b.writeDockerManifest(tw); err != nil {
			return err
		}
	}
	return tw.Close()
}

// dockerManifestEntry is the docker-save manifest.json Docker's own image store loads from, with no RepoTags.
type dockerManifestEntry struct {
	Config   string
	RepoTags []string
	Layers   []string
}

// writeDockerManifest restates the verified manifest's config and layers for Docker's own image store, which
// reads nothing else; it comes last, after the blobs it points at, and names nothing.
func (b *BuiltImage) writeDockerManifest(tw *tar.Writer) error {
	entry := dockerManifestEntry{Config: blobEntry(b.Config), Layers: make([]string, 0, len(b.Layers))}
	for _, layer := range b.Layers {
		entry.Layers = append(entry.Layers, blobEntry(layer))
	}
	body, err := json.Marshal([]dockerManifestEntry{entry})
	if err != nil {
		return err
	}
	return writeFile(tw, "manifest.json", body)
}

func blobEntry(desc ocispec.Descriptor) string {
	return path.Join(ocispec.ImageBlobsDir, string(desc.Digest.Algorithm()), desc.Digest.Encoded())
}

func writeFile(tw *tar.Writer, name string, body []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
		return err
	}
	_, err := tw.Write(body)
	return err
}

// copyBlob streams one blob from the registry into the archive, exactly its stated size, hashing as it goes.
func (b *BuiltImage) copyBlob(ctx context.Context, tw *tar.Writer, blob ocispec.Descriptor) error {
	resp, err := b.client.sendBlob(ctx, "/v2/"+b.repository+"/blobs/"+string(blob.Digest), pullGrant(b.repository))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("read blob %s: registry answered %d", blob.Digest, resp.StatusCode)
	}
	if err := tw.WriteHeader(&tar.Header{Name: blobEntry(blob), Typeflag: tar.TypeReg, Mode: 0o644, Size: blob.Size}); err != nil {
		return err
	}
	verifier := blob.Digest.Verifier()
	if _, err := io.CopyN(io.MultiWriter(tw, verifier), resp.Body, blob.Size); err != nil {
		return fmt.Errorf("read blob %s: %w", blob.Digest, err)
	}
	if extra, _ := resp.Body.Read(make([]byte, 1)); extra > 0 {
		return fmt.Errorf("blob %s is longer than its %d bytes", blob.Digest, blob.Size)
	}
	if !verifier.Verified() {
		return fmt.Errorf("blob %s does not hash to its digest", blob.Digest)
	}
	return nil
}

// sendBlob is a GET of one blob with a token for grant alone, on the client without a whole-request timeout.
func (c *Client) sendBlob(ctx context.Context, target string, grant Grant) (*http.Response, error) {
	req, err := c.newRequest(ctx, http.MethodGet, target, grant, nil)
	if err != nil {
		return nil, err
	}
	return c.blobs.Do(req)
}

// grantRepository is the grant type of a repository's own actions.
const grantRepository = "repository"

// pullGrant reads one repository.
func pullGrant(repository string) Grant {
	return Grant{Type: grantRepository, Name: repository, Actions: []string{"pull"}}
}
