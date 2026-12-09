package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

type spyListen struct{ called bool }

func (s *spyListen) listen(string, string) (net.Listener, error) {
	s.called = true
	return nil, errors.New("must not be called")
}

func TestFlagOffListensOnNothing(t *testing.T) {
	spy := &spyListen{}
	for _, flag := range []string{"", "false", "TRUE", "1", "yes"} {
		err := run(context.Background(), env(map[string]string{"FEATURE_S3": flag, "PROVISIONING_URL": "http://p"}), spy.listen)
		if !errors.Is(err, errFlagOff) || spy.called {
			t.Fatalf("FEATURE_S3=%q: err=%v listened=%v", flag, err, spy.called)
		}
	}
}

func TestConfigRefusesWhatCannotWork(t *testing.T) {
	good := map[string]string{"FEATURE_S3": "true", "PROVISIONING_URL": "http://p", "S3_GATEWAY_TOKEN": "t", "S3_GATEWAY_DIRECT": "true"}
	if _, err := loadConfig(env(good)); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(map[string]string){
		"no control plane":                  func(m map[string]string) { delete(m, "PROVISIONING_URL") },
		"no token":                          func(m map[string]string) { delete(m, "S3_GATEWAY_TOKEN") },
		"bad proxies":                       func(m map[string]string) { m["TRUSTED_PROXIES"] = "not-a-cidr" },
		"bad number":                        func(m map[string]string) { m["S3_GATEWAY_NETWORK_FAILURES"] = "many" },
		"bad per key cap":                   func(m map[string]string) { m["S3_GATEWAY_PER_KEY_IN_FLIGHT"] = "0" },
		"bad write stall":                   func(m map[string]string) { m["S3_GATEWAY_WRITE_STALL_SECONDS"] = "soon" },
		"no proxy list and not said direct": func(m map[string]string) { delete(m, "S3_GATEWAY_DIRECT") },
	} {
		values := map[string]string{}
		for k, v := range good {
			values[k] = v
		}
		mutate(values)
		if _, err := loadConfig(env(values)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestTokenFileIsReadEveryTimeSoARotationIsPickedUp(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(env(map[string]string{"FEATURE_S3": "true", "PROVISIONING_URL": "http://p", "S3_GATEWAY_TOKEN_FILE": file, "S3_GATEWAY_DIRECT": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := cfg.token(); got != "first" {
		t.Fatalf("token = %q", got)
	}
	if err := os.WriteFile(file, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := cfg.token(); got != "second" {
		t.Fatalf("after rotation = %q", got)
	}
}

func TestFlagOnServesUntilStopped(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	listening := make(chan net.Addr, 1)
	listen := func(network, address string) (net.Listener, error) {
		l, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			listening <- l.Addr()
		}
		return l, err
	}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, env(map[string]string{"FEATURE_S3": "true", "PROVISIONING_URL": "http://p", "S3_GATEWAY_TOKEN": "t", "S3_GATEWAY_DIRECT": "true"}), listen)
	}()
	select {
	case <-listening:
	case <-time.After(5 * time.Second):
		t.Fatal("never listened")
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
}

func TestTrustedProxiesOrAnExplicitDirectDeclarationIsRequired(t *testing.T) {
	base := map[string]string{"FEATURE_S3": "true", "PROVISIONING_URL": "http://p", "S3_GATEWAY_TOKEN": "t"}
	if _, err := loadConfig(env(base)); err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
		t.Fatalf("neither TRUSTED_PROXIES nor S3_GATEWAY_DIRECT: %v", err)
	}
	for name, extra := range map[string]map[string]string{
		"a proxy list": {"TRUSTED_PROXIES": "10.0.0.0/8"}, "direct": {"S3_GATEWAY_DIRECT": "true"},
	} {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		for k, v := range extra {
			values[k] = v
		}
		if _, err := loadConfig(env(values)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	base["S3_GATEWAY_DIRECT"] = "yes"
	if _, err := loadConfig(env(base)); err == nil {
		t.Error("S3_GATEWAY_DIRECT other than true was accepted")
	}
}
