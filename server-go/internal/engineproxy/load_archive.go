package engineproxy

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"regexp"
	"slices"
	"strings"
)

// An image load carries one OCI layout that provisioning wrote from blobs it read by digest from the platform's
// registry (EXC-677). The proxy re-writes it entry by entry, so nothing reaches the engine that was not checked:
// no name anywhere (index.json annotations, a docker-save manifest.json or repositories), only the layout's own
// files, every blob hashing to its name, and no more than the cap. A violation found mid-blob cuts the stream,
// which fails the engine's load. Docker's own (graphdriver) image store reads only manifest.json, so there the
// layout also carries one, after the blobs: no RepoTags, and exactly the config and layers the verified manifest
// lists. A repositories file is never taken.

const (
	// maxLoadLayoutFile caps index.json and oci-layout, read into memory.
	maxLoadLayoutFile = 64 << 10
	// maxLoadManifest caps the manifest blob, read into memory for its config digest.
	maxLoadManifest = 4 << 20
	// maxLoadEntries caps the files one archive may hold.
	maxLoadEntries = 10_000
)

// The layout's own files, by the names the OCI image layout gives them.
const (
	ociLayoutFile = "oci-layout"
	ociIndexFile  = "index.json"
	// sha256Prefix starts every digest a load's blobs are named by.
	sha256Prefix = "sha256:"
	// dockerManifestFile is what Docker's own image store loads from, the docker-save format.
	dockerManifestFile = "manifest.json"
)

var (
	loadBlobPath   = regexp.MustCompile(`^blobs/sha256/([0-9a-f]{64})$`)
	loadDigest     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	loadManifestMT = map[string]bool{"application/vnd.oci.image.manifest.v1+json": true, "application/vnd.docker.distribution.manifest.v2+json": true}
)

// loadedArchive is what a checked archive holds: its one manifest and that manifest's config and layers, all
// verified digests. dockerManifest says the engine's store needs a manifest.json; sawDockerManifest that it came.
type loadedArchive struct {
	manifest, config  string
	layers            []string
	sawLayout         bool
	dockerManifest    bool
	sawDockerManifest bool
	blobs             map[string]bool
	entries           int
}

// capReader fails once more than limit bytes have been read, and stays failed: io.ReadFull drops an error
// that comes with the last bytes it asked for, so over() is asked again at the end.
type capReader struct {
	r     io.Reader
	left  int64
	limit int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, c.over()
	}
	n, err := c.r.Read(p)
	if c.left -= int64(n); c.left < 0 {
		return n, c.over()
	}
	return n, err
}

func (c *capReader) over() error {
	if c.left < 0 {
		return refuse("the image archive is larger than %d bytes", c.limit)
	}
	return nil
}

// copyLoadArchive checks src and writes what it checked to dst, at most limit bytes read. dockerManifest is
// whether the engine's image store reads manifest.json (Docker's own store) rather than the OCI layout.
func copyLoadArchive(dst io.Writer, src io.Reader, limit int64, dockerManifest bool) (loadedArchive, error) {
	archive := loadedArchive{blobs: map[string]bool{}, dockerManifest: dockerManifest}
	capped := &capReader{r: src, left: limit, limit: limit}
	tr := tar.NewReader(capped)
	tw := tar.NewWriter(dst)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return archive, loadArchiveError(err)
		}
		if err := archive.copyEntry(tw, tr, header); err != nil {
			return archive, err
		}
		if err := capped.over(); err != nil {
			return archive, err
		}
	}
	if err := capped.over(); err != nil {
		return archive, err
	}
	if err := archive.complete(); err != nil {
		return archive, err
	}
	return archive, tw.Close()
}

// loadArchiveError keeps a refusal (the cap) as one; anything else the archive's reader said is a bad archive.
func loadArchiveError(err error) error {
	if errors.Is(err, ErrRefused) {
		return err
	}
	return fmt.Errorf("%w: the image archive could not be read or passed on: %w", ErrRefused, err)
}

func (a *loadedArchive) copyEntry(tw *tar.Writer, tr io.Reader, header *tar.Header) error {
	if a.entries++; a.entries > maxLoadEntries {
		return refuse("the image archive holds more than %d files", maxLoadEntries)
	}
	name := strings.TrimPrefix(header.Name, "./")
	if header.Typeflag == tar.TypeDir && (name == "blobs/" || name == "blobs/sha256/") {
		return nil
	}
	if header.Typeflag != tar.TypeReg || header.Size < 0 {
		return refuse("the image archive's %q is not a plain file", header.Name)
	}
	switch {
	case name == ociLayoutFile:
		return a.copyLayoutFile(tw, tr, header.Size)
	case name == ociIndexFile:
		return a.copyIndex(tw, tr, header.Size)
	case loadBlobPath.MatchString(name):
		return a.copyBlob(tw, tr, sha256Prefix+loadBlobPath.FindStringSubmatch(name)[1], header.Size)
	case name == dockerManifestFile:
		return a.copyDockerManifest(tw, tr, header.Size)
	case name == "repositories":
		return refuse("the image archive carries repositories, which names images; a load carries no names")
	}
	return refuse("the image archive's %q is not part of an OCI layout", header.Name)
}

func readLoadSmall(tr io.Reader, size, limit int64, what string) ([]byte, error) {
	if size > limit {
		return nil, refuse("the image archive's %s is over %d bytes", what, limit)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(tr, body); err != nil {
		return nil, loadArchiveError(err)
	}
	return body, nil
}

func writeLoadEntry(tw *tar.Writer, name string, body []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
		return err
	}
	_, err := tw.Write(body)
	return err
}

func (a *loadedArchive) copyLayoutFile(tw *tar.Writer, tr io.Reader, size int64) error {
	if a.sawLayout || len(a.blobs) > 0 {
		return refuse("the image archive's oci-layout comes once, before the blobs")
	}
	body, err := readLoadSmall(tr, size, maxLoadLayoutFile, "oci-layout")
	if err != nil {
		return err
	}
	var layout struct {
		ImageLayoutVersion string `json:"imageLayoutVersion"`
	}
	if err := strictJSON(body, &layout); err != nil || layout.ImageLayoutVersion != "1.0.0" {
		return refuse("the image archive's oci-layout is not version 1.0.0")
	}
	a.sawLayout = true
	return writeLoadEntry(tw, ociLayoutFile, body)
}

// loadIndex is the only index.json a load may carry: one manifest, nothing that names it.
type loadIndex struct {
	SchemaVersion int    `json:"schemaVersion"`
	MediaType     string `json:"mediaType,omitempty"`
	Manifests     []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
	} `json:"manifests"`
}

// copyIndex admits index.json with exactly one manifest and no annotations at all: org.opencontainers.image.ref.name
// and io.containerd.image.name are what an engine reads a name from. Unknown fields are refused, annotations included.
func (a *loadedArchive) copyIndex(tw *tar.Writer, tr io.Reader, size int64) error {
	if a.manifest != "" || len(a.blobs) > 0 {
		return refuse("the image archive's index.json comes once, before the blobs")
	}
	body, err := readLoadSmall(tr, size, maxLoadLayoutFile, "index.json")
	if err != nil {
		return err
	}
	var index loadIndex
	if err := strictJSON(body, &index); err != nil {
		return refuse("the image archive's index.json may hold only one manifest's type, digest and size, no names: %v", err)
	}
	if index.SchemaVersion != 2 || (index.MediaType != "" && index.MediaType != "application/vnd.oci.image.index.v1+json") || len(index.Manifests) != 1 {
		return refuse("the image archive's index.json must name exactly one image")
	}
	only := index.Manifests[0]
	if !loadManifestMT[only.MediaType] || !loadDigest.MatchString(only.Digest) || only.Size <= 0 {
		return refuse("the image archive's index.json must name one image manifest by digest")
	}
	a.manifest = only.Digest
	return writeLoadEntry(tw, ociIndexFile, body)
}

// strictJSON decodes one JSON value, refusing fields into does not declare.
func strictJSON(body []byte, into any) error {
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

func (a *loadedArchive) copyBlob(tw *tar.Writer, tr io.Reader, digest string, size int64) error {
	if a.blobs[digest] {
		return refuse("the image archive holds blob %s twice", digest)
	}
	if digest == a.manifest {
		return a.copyManifest(tw, tr, size)
	}
	if err := tw.WriteHeader(&tar.Header{Name: blobName(digest), Typeflag: tar.TypeReg, Mode: 0o644, Size: size}); err != nil {
		return err
	}
	sum := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(tw, sum), tr, size); err != nil {
		return loadArchiveError(err)
	}
	return a.verified(digest, sum)
}

func (a *loadedArchive) verified(digest string, sum hash.Hash) error {
	if sha256Prefix+hex.EncodeToString(sum.Sum(nil)) != digest {
		return refuse("the image archive's blob %s does not hash to its name", digest)
	}
	a.blobs[digest] = true
	return nil
}

// copyManifest reads the manifest the index names: its bytes must hash to that digest, and its config is the
// digest the engine names the image by on its own image store.
func (a *loadedArchive) copyManifest(tw *tar.Writer, tr io.Reader, size int64) error {
	body, err := readLoadSmall(tr, size, maxLoadManifest, "manifest")
	if err != nil {
		return err
	}
	sum := sha256.New()
	sum.Write(body)
	if err := a.verified(a.manifest, sum); err != nil {
		return err
	}
	type descriptor struct {
		Digest string `json:"digest"`
	}
	var manifest struct {
		SchemaVersion int          `json:"schemaVersion"`
		Config        descriptor   `json:"config"`
		Layers        []descriptor `json:"layers"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil || manifest.SchemaVersion != 2 || !loadDigest.MatchString(manifest.Config.Digest) {
		return refuse("the image archive's manifest names no config by digest")
	}
	for _, layer := range manifest.Layers {
		if !loadDigest.MatchString(layer.Digest) {
			return refuse("the image archive's manifest names a layer that is not a sha256 digest")
		}
		a.layers = append(a.layers, layer.Digest)
	}
	a.config = manifest.Config.Digest
	return writeLoadEntry(tw, blobName(a.manifest), body)
}

// dockerManifestEntry is the only manifest.json a load may carry: one image's config and layers, no RepoTags.
type dockerManifestEntry struct {
	Config   string   `json:"Config"`
	RepoTags []string `json:"RepoTags"`
	Layers   []string `json:"Layers"`
}

// copyDockerManifest admits manifest.json only where the engine's store reads it, only after the manifest it
// restates, and only naming nothing: no RepoTags, no other field, and exactly that manifest's config and layers.
func (a *loadedArchive) copyDockerManifest(tw *tar.Writer, tr io.Reader, size int64) error {
	if !a.dockerManifest {
		return refuse("the image archive carries manifest.json, which this engine's image store does not load")
	}
	if a.sawDockerManifest || !a.blobs[a.manifest] {
		return refuse("the image archive's manifest.json comes once, after the image's manifest")
	}
	body, err := readLoadSmall(tr, size, maxLoadLayoutFile, dockerManifestFile)
	if err != nil {
		return err
	}
	var entries []dockerManifestEntry
	if err := strictJSON(body, &entries); err != nil || len(entries) != 1 {
		return refuse("the image archive's manifest.json may hold one image's Config and Layers only")
	}
	only := entries[0]
	if len(only.RepoTags) > 0 {
		return refuse("the image archive's manifest.json carries RepoTags, which name images; a load carries no names")
	}
	want := make([]string, 0, len(a.layers))
	for _, layer := range a.layers {
		want = append(want, blobName(layer))
	}
	if only.Config != blobName(a.config) || !slices.Equal(only.Layers, want) {
		return refuse("the image archive's manifest.json does not restate the verified manifest's config and layers")
	}
	a.sawDockerManifest = true
	return writeLoadEntry(tw, dockerManifestFile, body)
}

func blobName(digest string) string {
	return "blobs/sha256/" + strings.TrimPrefix(digest, sha256Prefix)
}

// complete holds the archive to a whole image: the layout file, the index, the manifest, its config, every
// layer it lists, and manifest.json where the engine's store loads from it.
func (a *loadedArchive) complete() error {
	switch {
	case !a.sawLayout || a.manifest == "":
		return refuse("the image archive has no oci-layout or index.json")
	case !a.blobs[a.manifest] || a.config == "":
		return refuse("the image archive lacks the manifest its index.json names")
	case !a.blobs[a.config]:
		return refuse("the image archive lacks its image's config")
	case a.dockerManifest && !a.sawDockerManifest:
		return refuse("the image archive lacks the manifest.json this engine's image store loads from")
	}
	for _, layer := range a.layers {
		if !a.blobs[layer] {
			return refuse("the image archive lacks layer %s its manifest lists", layer)
		}
	}
	return nil
}

// errLoadNotOne answers an engine that did not report exactly one loaded image by id.
var errLoadNotOne = errors.New("the engine did not report one image loaded by id")

// loadedImageID reads the engine's answer to a quiet load: exactly one "Loaded image ID:" and no image loaded by name.
func loadedImageID(body []byte) (string, error) {
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	id := ""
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
		line := strings.TrimSpace(message.Stream)
		loaded, isID := strings.CutPrefix(line, "Loaded image ID: ")
		switch {
		case isID && id == "" && loadDigest.MatchString(loaded):
			id = loaded
		case strings.HasPrefix(line, "Loaded image"):
			return "", refuse("the engine loaded more than one image or one by name: %q", line)
		}
	}
	if id == "" {
		return "", errLoadNotOne
	}
	return id, nil
}
