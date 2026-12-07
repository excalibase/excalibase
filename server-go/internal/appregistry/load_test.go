package appregistry

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// pushed is an image pushed through the client to the fake registry, as a build's publish does.
func pushed(t *testing.T, client *Client, layout *Layout) string {
	t.Helper()
	digest, err := client.Push(context.Background(), "proj-a/api", layout, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func archiveOf(t *testing.T, image *BuiltImage) []byte {
	t.Helper()
	return archiveFor(t, image, false)
}

func archiveFor(t *testing.T, image *BuiltImage, dockerManifest bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := image.WriteArchive(context.Background(), &buf, dockerManifest); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBuiltImage_APushedImageComesBackAsALayoutThatNamesNothing(t *testing.T) {
	client, _, layout := pushFixture(t)
	digest := pushed(t, client, layout)
	image, err := client.ResolveBuilt(context.Background(), "proj-a/api", digest, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	if string(image.Manifest.Digest) != digest || image.Config.Digest != layout.Blobs[0].Digest {
		t.Fatalf("resolved %s config %s, pushed %s", image.Manifest.Digest, image.Config.Digest, digest)
	}
	archive := archiveOf(t, image)
	back, err := readLayout(t, archive)
	if err != nil {
		t.Fatalf("the archive is not the OCI layout it should be: %v", err)
	}
	if back.Root.Digest != layout.Root.Digest || len(back.Blobs) != len(layout.Blobs) || len(back.Root.Annotations) != 0 {
		t.Fatalf("the archive holds %+v, pushed %+v", back.Root, layout.Root)
	}
	if bytes.Contains(archive, []byte("ref.name")) || bytes.Contains(archive, []byte("manifest.json")) {
		t.Error("the archive names its image")
	}
}

func TestBuiltImage_AnIndexLoadsTheHostsPlatformOnly(t *testing.T) {
	client, _, _ := pushFixture(t)
	amd, amdRoot := image(t, "amd64", nil)
	arm, armRoot := image(t, "arm64", nil)
	amdRoot.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	armRoot.Platform = &ocispec.Platform{OS: "linux", Architecture: "arm64"}
	nested := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{amdRoot, armRoot}}
	nested.SchemaVersion = 2
	indexBlob, indexDesc := blob(jsonOf(t, nested))
	indexDesc.MediaType = ocispec.MediaTypeImageIndex
	// Both share the one layer, so the archive holds it once.
	entries := append(append([]entry{layoutFile, indexEntry(t, indexDesc), indexBlob}, amd...), arm[0], arm[2])
	layout, err := readLayout(t, tarOf(t, entries...))
	if err != nil {
		t.Fatal(err)
	}
	digest := pushed(t, client, layout)
	resolved, err := client.ResolveBuilt(context.Background(), "proj-a/api", digest, "linux/arm64")
	if err != nil || resolved.Manifest.Digest != armRoot.Digest {
		t.Fatalf("resolved %+v, %v; want the arm64 manifest", resolved, err)
	}
	if _, err := client.ResolveBuilt(context.Background(), "proj-a/api", digest, "linux/s390x"); err == nil {
		t.Error("a platform the image does not hold")
	}
}

func TestBuiltImage_RefusesBytesThatDoNotHashToTheirDigest(t *testing.T) {
	client, registry, layout := pushFixture(t)
	digest := pushed(t, client, layout)
	registry.tamper = func(body []byte) []byte { return append(body, ' ') }
	if _, err := client.ResolveBuilt(context.Background(), "proj-a/api", digest, "linux/amd64"); err == nil {
		t.Error("a manifest that hashes to another digest was taken")
	}
	registry.tamper = nil
	image, err := client.ResolveBuilt(context.Background(), "proj-a/api", digest, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	registry.tamper = func(body []byte) []byte { return bytes.ToUpper(body) }
	if err := image.WriteArchive(context.Background(), &bytes.Buffer{}, false); err == nil {
		t.Error("a layer that hashes to another digest was written")
	}
	if _, err := client.ResolveBuilt(context.Background(), "proj-a/api", "latest", "linux/amd64"); err == nil {
		t.Error("an image resolved by a tag")
	}
}

func TestInternal_ParseBuiltTakesTheProjectsOwnImageByDigestOnly(t *testing.T) {
	internal, err := NewInternal("registry.excalibase.internal", nil)
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + string(bytes.Repeat([]byte("a"), 64))
	repository, got, err := internal.ParseBuilt("registry.excalibase.internal/proj-a/api@"+digest, "proj-a")
	if err != nil || repository != "proj-a/api" || got != digest {
		t.Fatalf("parse = %q %q %v", repository, got, err)
	}
	for _, image := range []string{
		"registry.excalibase.internal/proj-b/api@" + digest,
		"registry.excalibase.internal/proj-a/api:latest",
		"registry.excalibase.internal/proj-a/api",
		"ghcr.io/proj-a/api@" + digest,
		"registry.excalibase.internal/proj-a/api/x@" + digest,
	} {
		if _, _, err := internal.ParseBuilt(image, "proj-a"); err == nil {
			t.Errorf("%s was taken as proj-a's built image", image)
		}
	}
}

// lastEntry answers an archive's entry names in order and the body of the last.
func lastEntry(t *testing.T, archive []byte) ([]string, []byte) {
	t.Helper()
	reader := tar.NewReader(bytes.NewReader(archive))
	var names []string
	var body []byte
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return names, body
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
		if body, err = io.ReadAll(reader); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBuiltImage_ForDockersOwnStoreTheLayoutEndsWithAManifestJSONThatNamesNothing(t *testing.T) {
	client, _, layout := pushFixture(t)
	image, err := client.ResolveBuilt(context.Background(), "proj-a/api", pushed(t, client, layout), "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	names, body := lastEntry(t, archiveFor(t, image, true))
	if names[len(names)-1] != "manifest.json" || slices.Contains(names, "repositories") {
		t.Fatalf("archive entries %v, want manifest.json last and no repositories", names)
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(body, &entries); err != nil || len(entries) != 1 {
		t.Fatalf("manifest.json %s: %v", body, err)
	}
	layers := make([]string, 0, len(image.Layers))
	for _, layer := range image.Layers {
		layers = append(layers, blobEntry(layer))
	}
	want := map[string]json.RawMessage{"Config": jsonOf(t, blobEntry(image.Config)), "RepoTags": json.RawMessage("null"), "Layers": jsonOf(t, layers)}
	if len(entries[0]) != len(want) {
		t.Fatalf("manifest.json %s, want only Config, RepoTags and Layers", body)
	}
	for key, value := range want {
		if string(entries[0][key]) != string(value) {
			t.Errorf("manifest.json %s = %s, want %s", key, entries[0][key], value)
		}
	}
}
