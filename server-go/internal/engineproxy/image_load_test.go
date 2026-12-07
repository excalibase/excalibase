package engineproxy

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
)

const builtRegistry = "registry.excalibase.internal"

// serveLoad reads the archive as the engine would: a stream that breaks is a failed load, never an image.
func (f *fakeEngine) serveLoad(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil {
		f.loadCut++
		http.Error(w, `{"message":"unexpected EOF"}`, http.StatusInternalServerError)
		return
	}
	f.loads = append(f.loads, body)
	_, _ = w.Write([]byte(f.loadReply))
}

func (f *fakeEngine) loadsTaken() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.loads)
}

type tarFile struct {
	name string
	body []byte
}

func sha(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func blobFile(body []byte) tarFile {
	return tarFile{name: "blobs/sha256/" + strings.TrimPrefix(sha(body), "sha256:"), body: body}
}

// builtArchive is the archive provisioning writes: oci-layout, index.json, then the manifest, config and layer.
type builtArchive struct {
	files                   []tarFile
	manifest, config, layer string
}

func newBuiltArchive(t *testing.T, indexExtra map[string]any) builtArchive {
	t.Helper()
	layer := []byte("a layer of the app's image")
	config := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	manifest := mustJSON(t, map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": sha(config), "size": len(config)},
		"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": sha(layer), "size": len(layer)}}})
	entry := map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": sha(manifest), "size": len(manifest)}
	index := map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": []any{entry}}
	for key, value := range indexExtra {
		index[key] = value
	}
	return builtArchive{files: []tarFile{{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)}, {"index.json", mustJSON(t, index)},
		blobFile(manifest), blobFile(config), blobFile(layer)}, manifest: sha(manifest), config: sha(config), layer: sha(layer)}
}

func (a builtArchive) tar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, file := range a.files {
		if err := tw.WriteHeader(&tar.Header{Name: file.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(file.body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(file.body)
	}
	_ = tw.Close()
	return buf.Bytes()
}

func loadPolicy() Policy {
	policy := testPolicy()
	policy.ImageLoadMax = 1 << 20
	policy.BuiltImageRegistries = []string{builtRegistry, "app-registry"}
	return policy
}

func loadedReply(id string) string { return `{"stream":"Loaded image ID: ` + id + `\n"}` + "\n" }

func postLoad(t *testing.T, base, query string, archive []byte) (*http.Response, string) {
	t.Helper()
	resp, err := http.Post(base+"/v1.47/images/load"+query, "application/x-tar", bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func TestImageLoad_ForwardsTheCheckedArchiveAndAnswersItsVerifiedID(t *testing.T) {
	for _, store := range []struct {
		name         string
		driverStatus [][2]string
		id           func(builtArchive) string
	}{
		{"the engine's own store names an image by its config", [][2]string{{"Backing Filesystem", "extfs"}}, func(a builtArchive) string { return a.config }},
		{"the containerd store names it by its manifest", [][2]string{{"driver-type", containerdSnapshotter}}, func(a builtArchive) string { return a.manifest }},
	} {
		t.Run(store.name, func(t *testing.T) {
			engine, proxy := newProxyWith(t, loadPolicy())
			archive := newBuiltArchive(t, nil)
			if store.driverStatus[0][0] != "driver-type" {
				archive = archive.withDockerManifest(t, nil)
			}
			engine.driverStatus, engine.loadReply = store.driverStatus, loadedReply(store.id(archive))
			resp, body := postLoad(t, proxy.URL, "?quiet=1", archive.tar(t))
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Loaded image ID: "+store.id(archive)) {
				t.Fatalf("load = %d %s", resp.StatusCode, body)
			}
			if engine.loadsTaken() != 1 || !bytes.Equal(engine.loads[0], archive.tar(t)) {
				t.Fatalf("the engine did not get the archive as checked")
			}
			if q := engine.queries["POST /v1.47/images/load"]; q != "quiet=1" {
				t.Errorf("forwarded query %q", q)
			}
		})
	}
}

// refusedLoad asserts a refusal that never became an image in the engine.
func refusedLoad(t *testing.T, engine *fakeEngine, resp *http.Response, body, why string) {
	t.Helper()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, why) {
		t.Errorf("load = %d %s, want 403 naming %q", resp.StatusCode, body, why)
	}
	if engine.loadsTaken() != 0 {
		t.Errorf("the engine read a whole archive that was refused")
	}
}

func TestImageLoad_RefusesAnArchiveThatCarriesNames(t *testing.T) {
	cases := map[string]func(t *testing.T) builtArchive{
		"a ref.name annotation on the index": func(t *testing.T) builtArchive {
			return newBuiltArchive(t, map[string]any{"annotations": map[string]string{"org.opencontainers.image.ref.name": "excalibase/provisioning:1.8.3"}})
		},
		"a ref.name on the manifest entry": func(t *testing.T) builtArchive {
			archive := newBuiltArchive(t, nil)
			archive.files[1].body = bytes.Replace(archive.files[1].body, []byte(`"mediaType":"application/vnd.oci.image.manifest.v1+json"`),
				[]byte(`"annotations":{"io.containerd.image.name":"docker.io/excalibase/provisioning:1.8.3"},"mediaType":"application/vnd.oci.image.manifest.v1+json"`), 1)
			return archive
		},
		"a docker-save manifest.json with RepoTags": func(t *testing.T) builtArchive {
			archive := newBuiltArchive(t, nil)
			archive.files = append(archive.files, tarFile{"manifest.json", []byte(`[{"Config":"x","RepoTags":["excalibase/provisioning:1.8.3"],"Layers":[]}]`)})
			return archive
		},
		"a repositories file": func(t *testing.T) builtArchive {
			archive := newBuiltArchive(t, nil)
			archive.files = append(archive.files, tarFile{"repositories", []byte(`{"excalibase/provisioning":{"1.8.3":"x"}}`)})
			return archive
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			engine, proxy := newProxyWith(t, loadPolicy())
			archive := build(t)
			engine.loadReply = loadedReply(archive.config)
			resp, body := postLoad(t, proxy.URL, "", archive.tar(t))
			refusedLoad(t, engine, resp, body, "name")
		})
	}
}

func TestImageLoad_RefusesAnArchiveOverTheCap(t *testing.T) {
	policy := loadPolicy()
	archive := newBuiltArchive(t, nil)
	archive.files[4].body = bytes.Repeat([]byte("x"), 8192)
	archive.files[4] = blobFile(archive.files[4].body)
	policy.ImageLoadMax = int64(len(archive.tar(t))) - 1024
	engine, proxy := newProxyWith(t, policy)
	engine.loadReply = loadedReply(archive.config)
	resp, body := postLoad(t, proxy.URL, "", archive.tar(t))
	refusedLoad(t, engine, resp, body, "larger than")
	if engine.reached("POST /v1.47/images/load") {
		t.Error("a load whose stated length is over the cap reached the engine")
	}

	// A body that does not say its length is cut where it passes the cap.
	req, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1.47/images/load", io.MultiReader(bytes.NewReader(archive.tar(t))))
	req.ContentLength = -1
	chunked, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(chunked.Body)
	chunked.Body.Close()
	refusedLoad(t, engine, chunked, string(answer), "larger than")
}

func TestImageLoad_RefusesAnIDOtherThanTheArchivesVerifiedDigest(t *testing.T) {
	archive := newBuiltArchive(t, nil)
	other := sha([]byte("a platform image"))
	for name, tc := range map[string]struct {
		driverStatus [][2]string
		reply        string
	}{
		"another image":                          {nil, loadedReply(other)},
		"the manifest on the engine's own store": {nil, loadedReply(archive.manifest)},
		"the config on the containerd store":     {[][2]string{{"driver-type", containerdSnapshotter}}, loadedReply(archive.config)},
		"two images":                             {nil, loadedReply(archive.config) + loadedReply(other)},
		"an image by name":                       {nil, `{"stream":"Loaded image: excalibase/provisioning:1.8.3\n"}`},
		"the id beside a name":                   {nil, loadedReply(archive.config) + `{"stream":"Loaded image: excalibase/provisioning:1.8.3\n"}`},
		"no image at all":                        {nil, `{"stream":"\n"}`},
	} {
		t.Run(name, func(t *testing.T) {
			engine, proxy := newProxyWith(t, loadPolicy())
			engine.driverStatus, engine.loadReply = tc.driverStatus, tc.reply
			sent := archive
			if tc.driverStatus == nil {
				sent = archive.withDockerManifest(t, nil)
			}
			resp, body := postLoad(t, proxy.URL, "", sent.tar(t))
			if resp.StatusCode == http.StatusOK {
				t.Fatalf("load answered 200 for %s: %s", name, body)
			}
		})
	}
}

func TestImageLoad_RefusesWhatIsNotOneVerifiedImage(t *testing.T) {
	cases := map[string]func(builtArchive) builtArchive{
		"a blob that does not hash to its name": func(a builtArchive) builtArchive {
			a.files[4].body = []byte("other bytes")
			return a
		},
		"blobs before the index": func(a builtArchive) builtArchive {
			a.files[1], a.files[2] = a.files[2], a.files[1]
			return a
		},
		"no config": func(a builtArchive) builtArchive {
			a.files = append(a.files[:3], a.files[4])
			return a
		},
		"a path outside the layout": func(a builtArchive) builtArchive {
			a.files = append(a.files, tarFile{"../etc/passwd", []byte("x")})
			return a
		},
		"two index entries": func(a builtArchive) builtArchive {
			a.files[1].body = bytes.Replace(a.files[1].body, []byte(`"manifests":[`), []byte(`"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"`+a.config+`","size":1},`), 1)
			return a
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			engine, proxy := newProxyWith(t, loadPolicy())
			archive := mutate(newBuiltArchive(t, nil))
			engine.driverStatus, engine.loadReply = containerdStatus, loadedReply(archive.manifest)
			resp, body := postLoad(t, proxy.URL, "", archive.tar(t))
			refusedLoad(t, engine, resp, body, "image archive")
		})
	}
}

func TestImageLoad_RefusedWhereLoadsAreOffOrTheQueryAsksForMore(t *testing.T) {
	archive := newBuiltArchive(t, nil)
	engine, proxy := newProxyWith(t, testPolicy())
	engine.loadReply = loadedReply(archive.config)
	resp, body := postLoad(t, proxy.URL, "", archive.tar(t))
	refusedLoad(t, engine, resp, body, "image loads are off")

	engine, proxy = newProxyWith(t, loadPolicy())
	engine.loadReply = loadedReply(archive.config)
	for _, query := range []string{"?platform=linux/arm64", "?quiet=0", "?quiet=1&tag=excalibase/provisioning:1.8.3"} {
		resp, body = postLoad(t, proxy.URL, query, archive.tar(t))
		refusedLoad(t, engine, resp, body, "only quiet=1")
	}
}

func TestBuiltImages_RunAndPullByIDOnly(t *testing.T) {
	policy := loadPolicy()
	byName := []string{
		builtRegistry + "/proj-a/api@" + sha([]byte("x")),
		builtRegistry + "/proj-a/api:latest",
		"REGISTRY.excalibase.internal:5000/proj-a/api:latest",
		builtRegistry + "./proj-a/api:latest",
		"app-registry/proj-a/api:latest",
	}
	for _, image := range byName {
		body := createBody(t, func(b map[string]any) { b["Image"] = image })
		if err := policy.CheckCreate("excalibase-p1-api", body); err == nil {
			t.Errorf("a create running %q by name was admitted", image)
		}
		if err := policy.CheckNotBuiltImageName(image); err == nil {
			t.Errorf("a pull of %q was admitted", image)
		}
	}
	for _, image := range []string{sha([]byte("x")), "postgres:17", "ghcr.io/acme/web:1.2", "registry.example.com/acme/web:1"} {
		body := createBody(t, func(b map[string]any) { b["Image"] = image })
		if err := policy.CheckCreate("excalibase-p1-api", body); err != nil {
			t.Errorf("a create of %q: %v", image, err)
		}
	}

	engine, proxy := newProxyWith(t, policy)
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/images/create?fromImage="+builtRegistry+"/proj-a/api&tag=latest", "")
	if resp.StatusCode != http.StatusForbidden || engine.reached("POST /v1.47/images/create") {
		t.Errorf("a pull from the registry of built images = %d", resp.StatusCode)
	}
}
