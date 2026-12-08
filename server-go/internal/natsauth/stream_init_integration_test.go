//go:build integration

package natsauth

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/moby/moby/api/types/container"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"sigs.k8s.io/yaml"
)

var natsBoxImage = imagepull.Mirrored("natsio/nats-box:0.14.5@sha256:0784ab710aefaf6ef037ed797ee7dcde613c6ad208c4dbff1945fc7c1b5b5375")

const (
	singleHostFile   = "../../../deploy/single-host/compose.yaml"
	streamInitName   = "nats-stream-init"
	rollupHeader     = "Nats-Rollup"
	rollupAll        = "all"
	namesKeySubject  = "$KV." + NamesBucket + "." + alphaKey
	oversizedNames   = 512 << 10
	oversizedOffsets = 128 << 10
)

// streamInitScript is what the single-host stack runs to make the buckets, exactly as the compose file spells it.
func streamInitScript(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(singleHostFile)
	if err != nil {
		t.Fatalf("read the compose file: %v", err)
	}
	var compose struct {
		Services map[string]struct {
			Command []string `json:"command"`
		} `json:"services"`
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		t.Fatalf("parse the compose file: %v", err)
	}
	command := compose.Services[streamInitName].Command
	if len(command) < 3 {
		t.Fatalf("%s has no script in %v", streamInitName, command)
	}
	return strings.ReplaceAll(command[2], "$$", "$")
}

// runStreamInit runs the shipped script against the bus as its admin, as the init container does.
func runStreamInit(t *testing.T, url string) {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, natsBoxImage); err != nil {
		t.Fatal(err)
	}
	init, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: natsBoxImage,
				Cmd:   []string{"sh", "-ec", streamInitScript(t)},
				Env: map[string]string{
					"NATS_URL": url, "NATS_USER": adminUser, "NATS_PASSWORD": adminSecret,
					"CDC_STREAM_MAX_AGE": "24h", "CDC_STREAM_MAX_BYTES": "1073741824",
				},
				HostConfigModifier: func(hostConfig *container.HostConfig) { hostConfig.NetworkMode = "host" },
				WaitingFor:         wait.ForExit().WithExitTimeout(90 * time.Second),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("run the stream init: %v", err)
	}
	t.Cleanup(func() { _ = init.Terminate(ctx) })
	state, err := init.State(ctx)
	if err != nil || state.ExitCode != 0 {
		logs, _ := init.Logs(ctx)
		var output strings.Builder
		if logs != nil {
			buf := make([]byte, 4096)
			count, _ := logs.Read(buf)
			output.Write(buf[:count])
		}
		t.Fatalf("stream init exited %v (%v): %s", state, err, output.String())
	}
}

func rollupPublish(js jetstream.JetStream, subject string) error {
	msg := nats.NewMsg(subject)
	msg.Header.Set(rollupHeader, rollupAll)
	msg.Data = []byte("{}")
	ctx, done := opContext()
	defer done()
	_, err := js.PublishMsg(ctx, msg)
	return err
}

func (f namesFixture) rollupCannotWipeAnotherProject(t *testing.T) {
	for _, tc := range []struct{ name, subject string }{
		{"names", namesKeySubject},
		{"offsets", "$KV." + OffsetsBucket + "." + offsetAlphaKey},
	} {
		if err := rollupPublish(f.watcherJS, tc.subject); err == nil {
			t.Errorf("%s: a rollup publish was accepted", tc.name)
		}
	}
	ctx, done := opContext()
	defer done()
	if entry, err := f.adminKV.Get(ctx, betaKey); err != nil || string(entry.Value()) != betaPayload {
		t.Fatalf("beta's names key did not survive: %v, %v", entry, err)
	}
	if entry, err := f.offsetsAdmin.Get(ctx, offsetBetaKey); err != nil || string(entry.Value()) != betaPayload {
		t.Fatalf("beta's offset did not survive: %v, %v", entry, err)
	}
}

func (f namesFixture) writesStayWithinTheKeyAndTheSize(t *testing.T) {
	ctx, done := opContext()
	defer done()
	if _, err := f.alpha.Put(ctx, alphaKey+".spam", []byte("{}")); err == nil {
		t.Error("a watcher wrote a second key under its own names key")
	}
	if _, err := f.alpha.Put(ctx, alphaKey, make([]byte, oversizedNames)); err == nil {
		t.Error("an oversized names value was accepted")
	}
	if _, err := f.offsets.Put(ctx, offsetAlphaKey, make([]byte, oversizedOffsets)); err == nil {
		t.Error("an oversized offset was accepted")
	}
}

func (f namesFixture) oneProjectCannotFillTheOffsetsBucket(t *testing.T) {
	abc := watcherBucket(t, f.url, "abc", OffsetsBucket)
	abcd := watcherBucket(t, f.url, "abcd", OffsetsBucket)
	for _, junk := range []string{"cdc.abc.junk1", "cdc.abc.shop.junk", "cdc.abc.shop.seeded.junk"} {
		ctx, done := opContext()
		if _, err := abc.Put(ctx, junk, []byte("{}")); err == nil {
			t.Errorf("abc wrote the key %q of its own invention", junk)
		}
		done()
	}
	ctx, done := opContext()
	defer done()
	if _, err := abc.Put(ctx, "cdc.abc.shop", []byte(namesPayload)); err != nil {
		t.Fatalf("abc saves its own offset: %v", err)
	}
	if _, err := abc.Put(ctx, "cdc.abc.shop.seeded", []byte("token")); err != nil {
		t.Fatalf("abc saves its own marker: %v", err)
	}
	if _, err := abcd.Put(ctx, "cdc.abcd.shop", []byte(namesPayload)); err != nil {
		t.Fatalf("abcd saves its offset beside abc: %v", err)
	}
}
