package appregistry

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// SelfCheckRepository holds only the probe image of SelfCheck. No project owns it: a project's id never has this name.
const SelfCheckRepository = "excalibase-selfcheck/probe"

// probeLimit is far above the probe's few hundred bytes.
const probeLimit = 1 << 16

// SelfCheck proves the registry end to end with provisioning's own key and address: it pushes a tiny image,
// reads it back by digest and removes its tag, so zot frees it. dir takes the image's files for the push.
// It answers the image's digest, or which step the registry refused.
func (c *Client) SelfCheck(ctx context.Context, dir string, at time.Time) (string, error) {
	archive, err := probeArchive(at)
	if err != nil {
		return "", err
	}
	layout, err := ReadLayout(bytes.NewReader(archive), dir, probeLimit)
	if err != nil {
		return "", fmt.Errorf("lay out the probe image: %w", err)
	}
	digest, err := c.Push(ctx, SelfCheckRepository, layout, at)
	if err != nil {
		return "", fmt.Errorf("push the probe image: %w", err)
	}
	if err := c.holds(ctx, digest, layout); err != nil {
		return "", fmt.Errorf("pushed the probe image but could not read it back: %w", err)
	}
	tag, err := PushTag(digest, at)
	if err != nil {
		return "", err
	}
	if err := c.Untag(ctx, SelfCheckRepository, tag); err != nil {
		return "", fmt.Errorf("pushed and read the probe image but could not remove it: %w", err)
	}
	return digest, nil
}

// holds reads the image at digest and requires every blob the layout pushed.
func (c *Client) holds(ctx context.Context, digest string, layout *Layout) error {
	stored, err := c.Blobs(ctx, SelfCheckRepository, digest)
	if err != nil {
		return err
	}
	for _, blob := range layout.Blobs {
		if stored[string(blob.Digest)] != blob.Size {
			return fmt.Errorf("the registry's image lacks %s", blob.Digest)
		}
	}
	return nil
}

// probeArchive is an OCI layout of one image whose config carries the time, so each run pushes its own.
func probeArchive(at time.Time) ([]byte, error) {
	config, err := json.Marshal(map[string]string{"architecture": "amd64", "os": "linux", "created": at.UTC().Format(time.RFC3339)})
	if err != nil {
		return nil, err
	}
	layer := []byte("excalibase registry self-check")
	manifest := ocispec.Manifest{MediaType: ocispec.MediaTypeImageManifest,
		Config: describe(config, ocispec.MediaTypeImageConfig), Layers: []ocispec.Descriptor{describe(layer, ocispec.MediaTypeImageLayer)}}
	manifest.SchemaVersion = 2
	manifestBody, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	index := ocispec.Index{Manifests: []ocispec.Descriptor{describe(manifestBody, ocispec.MediaTypeImageManifest)}}
	index.SchemaVersion = 2
	indexBody, err := json.Marshal(index)
	if err != nil {
		return nil, err
	}
	files := []struct {
		name string
		body []byte
	}{{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)}, {"index.json", indexBody},
		{blobName(config), config}, {blobName(layer), layer}, {blobName(manifestBody), manifestBody}}
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for _, file := range files {
		if err := writer.WriteHeader(&tar.Header{Name: file.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(file.body))}); err != nil {
			return nil, err
		}
		if _, err := writer.Write(file.body); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return archive.Bytes(), nil
}

func sha256Hex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func blobName(body []byte) string { return "blobs/sha256/" + sha256Hex(body) }

func describe(body []byte, mediaType string) ocispec.Descriptor {
	return ocispec.Descriptor{MediaType: mediaType, Digest: digest.Digest("sha256:" + sha256Hex(body)), Size: int64(len(body))}
}
