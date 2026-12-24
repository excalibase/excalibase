package service

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/logdrain"
)

// fakeNames answers each listed name with its addresses; any other has one public address.
type fakeNames map[string]string

func (f fakeNames) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if host == "unknown.example.com" {
		return nil, errors.New("no such host")
	}
	listed, ok := f[host]
	if !ok {
		listed = "93.184.216.34"
	}
	var found []netip.Addr
	for _, part := range strings.Split(listed, ",") {
		found = append(found, netip.MustParseAddr(part))
	}
	return found, nil
}

// A name that leads inside is refused when it is saved, not only when the first line is sent (EXC-1242).
func TestALogDrainToANameThatLeadsInsideIsRefusedAtSave(t *testing.T) {
	f := newDrainFixture(t)
	create := func(url string) error {
		_, err := f.svc.Create(context.Background(), "proj-a", "user-1", CreateLogDrainInput{Name: "d", Kind: logdrain.KindHTTPS, URL: url})
		return err
	}
	for _, url := range []string{"https://inside.example.com/in", "https://half.example.com/in"} {
		if err := create(url); !errors.Is(err, logdrain.ErrInvalidDrain) || !strings.Contains(err.Error(), "public address") {
			t.Errorf("%s: %v", url, err)
		}
	}
	// A name that does not answer just now is kept; every send checks it again.
	if err := create("https://unknown.example.com/in"); err != nil {
		t.Errorf("a name that does not resolve: %v", err)
	}
	drain, err := f.svc.Create(context.Background(), "proj-a", "user-1", CreateLogDrainInput{Name: "ok", Kind: logdrain.KindHTTPS, URL: "https://logs.example.com/in"})
	if err != nil {
		t.Fatal(err)
	}
	inside := "https://inside.example.com/in"
	if _, err := f.svc.Update(context.Background(), "proj-a", drain.ID, UpdateLogDrainInput{URL: &inside}); !errors.Is(err, logdrain.ErrInvalidDrain) {
		t.Errorf("an update: %v", err)
	}
}
