package engineproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var containerdStatus = [][2]string{{"driver-type", containerdSnapshotter}}

// withDockerManifest adds the manifest.json Docker's own image store reads, after the blobs, as provisioning writes it.
func (a builtArchive) withDockerManifest(t *testing.T, repoTags any) builtArchive {
	t.Helper()
	entry := map[string]any{"Config": blobName(a.config), "Layers": []string{blobName(a.layer)}}
	if repoTags != nil {
		entry["RepoTags"] = repoTags
	}
	a.files = append(append([]tarFile{}, a.files...), tarFile{"manifest.json", mustJSON(t, []any{entry})})
	return a
}

func TestImageLoad_TheEnginesOwnStoreTakesAManifestJSONThatNamesNothing(t *testing.T) {
	for name, repoTags := range map[string]any{"no RepoTags": nil, "empty RepoTags": []string{}} {
		t.Run(name, func(t *testing.T) {
			engine, proxy := newProxyWith(t, loadPolicy())
			archive := newBuiltArchive(t, nil).withDockerManifest(t, repoTags)
			engine.loadReply = loadedReply(archive.config)
			resp, body := postLoad(t, proxy.URL, "?quiet=1", archive.tar(t))
			if resp.StatusCode != http.StatusOK || engine.loadsTaken() != 1 {
				t.Fatalf("load = %d %s", resp.StatusCode, body)
			}
		})
	}
}

func TestImageLoad_RefusesAManifestJSONThatNamesOrPointsElsewhere(t *testing.T) {
	cases := map[string]func(t *testing.T) (builtArchive, [][2]string){
		"RepoTags": func(t *testing.T) (builtArchive, [][2]string) {
			return newBuiltArchive(t, nil).withDockerManifest(t, []string{"excalibase/provisioning:1.8.3"}), nil
		},
		"another config": func(t *testing.T) (builtArchive, [][2]string) {
			a := newBuiltArchive(t, nil)
			a.config = sha([]byte("x"))
			return a.withDockerManifest(t, nil), nil
		},
		"a layer the manifest does not list": func(t *testing.T) (builtArchive, [][2]string) {
			a := newBuiltArchive(t, nil)
			a.layer = sha([]byte("x"))
			return a.withDockerManifest(t, nil), nil
		},
		"a field beyond Config, RepoTags and Layers": func(t *testing.T) (builtArchive, [][2]string) {
			a := newBuiltArchive(t, nil)
			a.files = append(a.files, tarFile{"manifest.json", []byte(`[{"Config":"` + blobName(a.config) + `","Layers":["` + blobName(a.layer) + `"],"Parent":"sha256:` + strings.Repeat("a", 64) + `"}]`)})
			return a, nil
		},
		"a second entry naming a platform image": func(t *testing.T) (builtArchive, [][2]string) {
			a := newBuiltArchive(t, nil)
			second := `{"Config":"` + blobName(a.config) + `","RepoTags":["excalibase/provisioning:1.8.3"],"Layers":["` + blobName(a.layer) + `"]}`
			a.files = append(a.files, tarFile{"manifest.json", []byte(`[{"Config":"` + blobName(a.config) + `","Layers":["` + blobName(a.layer) + `"]},` + second + `]`)})
			return a, nil
		},
		"before the image's manifest": func(t *testing.T) (builtArchive, [][2]string) {
			// Before the manifest no config is known, so even an empty restatement must not pass.
			a := newBuiltArchive(t, nil)
			early := tarFile{"manifest.json", []byte(`[{"Config":"blobs/sha256/","Layers":[]}]`)}
			a.files = append([]tarFile{a.files[0], a.files[1], early}, a.files[2:]...)
			return a, nil
		},
		"on the containerd store": func(t *testing.T) (builtArchive, [][2]string) {
			return newBuiltArchive(t, nil).withDockerManifest(t, nil), containerdStatus
		},
		"none on the engine's own store": func(t *testing.T) (builtArchive, [][2]string) {
			return newBuiltArchive(t, nil), nil
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			engine, proxy := newProxyWith(t, loadPolicy())
			archive, status := build(t)
			engine.driverStatus, engine.loadReply = status, loadedReply(archive.config)
			resp, body := postLoad(t, proxy.URL, "", archive.tar(t))
			refusedLoad(t, engine, resp, body, "manifest.json")
		})
	}
}

func TestImageLoad_RefusesAnArchiveMissingALayerItsManifestLists(t *testing.T) {
	engine, proxy := newProxyWith(t, loadPolicy())
	archive := newBuiltArchive(t, nil)
	archive.files = archive.files[:4]
	engine.driverStatus, engine.loadReply = containerdStatus, loadedReply(archive.manifest)
	resp, body := postLoad(t, proxy.URL, "", archive.tar(t))
	refusedLoad(t, engine, resp, body, "layer")
}

// stalledLoad starts a load that sends part of its archive and then nothing; stop ends it.
func stalledLoad(t *testing.T, base string, archive []byte) (answered chan *http.Response, stop func()) {
	t.Helper()
	reader, writer := io.Pipe()
	answered = make(chan *http.Response, 1)
	go func() {
		resp, err := http.Post(base+"/v1.47/images/load", "application/x-tar", reader)
		if err != nil {
			answered <- nil
			return
		}
		resp.Body.Close()
		answered <- resp
	}()
	_, _ = writer.Write(archive[:1024])
	return answered, func() { _ = writer.Close() }
}

func loadHandler(t *testing.T) (*fakeEngine, *Handler, *httptest.Server) {
	t.Helper()
	engine, handler := newHandlerWith(t, loadPolicy())
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	engine.driverStatus = containerdStatus
	return engine, handler, proxy
}

func TestImageLoad_ASlowSenderIsCutOffAtTheDeadline(t *testing.T) {
	engine, handler, proxy := loadHandler(t)
	handler.WithImageLoadTimeout(200 * time.Millisecond)
	archive := newBuiltArchive(t, nil)
	answered, stop := stalledLoad(t, proxy.URL, archive.tar(t))
	defer stop()
	select {
	case resp := <-answered:
		if resp == nil || resp.StatusCode != http.StatusRequestTimeout {
			t.Fatalf("a stalled load answered %v, want 408", resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled load was never cut off")
	}
	if engine.loadsTaken() != 0 || len(handler.loadSlots) != 0 {
		t.Fatalf("loads %d, slots still held %d", engine.loadsTaken(), len(handler.loadSlots))
	}
}

func TestImageLoad_OnlyAFewLoadsRunAtOnce(t *testing.T) {
	engine, handler, proxy := loadHandler(t)
	handler.bodyCheckWait = 50 * time.Millisecond
	archive := newBuiltArchive(t, nil)
	var stops []func()
	for range cap(handler.loadSlots) {
		_, stop := stalledLoad(t, proxy.URL, archive.tar(t))
		stops = append(stops, stop)
	}
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(handler.loadSlots) < cap(handler.loadSlots) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if cap(handler.loadSlots) < 1 || cap(handler.loadSlots) > 2 {
		t.Fatalf("%d loads may run at once, want 1 or 2", cap(handler.loadSlots))
	}
	engine.loadReply = loadedReply(archive.manifest)
	resp, body := postLoad(t, proxy.URL, "", archive.tar(t))
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a load past the limit = %d %s, want 503", resp.StatusCode, body)
	}
}
