package engineproxy

import (
	"net/http"
	"testing"
)

func TestCheckExecCommandAdmitsWhatProvisioningRuns(t *testing.T) {
	for name, body := range map[string]string{
		"pg_isready": `{"Cmd":["pg_isready","-h","127.0.0.1","-U","postgres"]}`,
		"psql":       `{"Cmd":["psql","-U","postgres","-d","app","-c","SELECT 1"],"AttachStdin":true}`,
		"pg_dump":    `{"Cmd":["pg_dump","-U","postgres","-d","app"]}`,
		"basebackup": `{"Cmd":["pg_basebackup","-U","postgres","-D","-"]}`,
		"mysql":      `{"Cmd":["mysql","--socket=/tmp/mysqld.sock","-uroot","-e","SELECT 1"]}`,
		"sh -s":      `{"Cmd":["sh","-s"],"AttachStdin":true}`,
		"sh -c":      `{"Cmd":["sh","-c","ls /walarchive"]}`,
		"bash -c":    `{"Cmd":["bash","-c","exec 3<>/dev/tcp/127.0.0.1/10260"]}`,
		"wal-g env":  `{"Cmd":["wal-g","backup-push","/var/lib/postgresql/data"],"Env":["WALG_S3_PREFIX=s3://b"]}`,
		"rm of wal":  `{"Cmd":["rm","-f","--","/walarchive/000000010000000000000001"]}`,
	} {
		if err := CheckExecCommand([]byte(body), false); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

func TestCheckExecCommandRefusesWhatProvisioningDoesNotRun(t *testing.T) {
	for name, body := range map[string]string{
		"no command":       `{}`,
		"empty command":    `{"Cmd":[]}`,
		"not a list":       `{"Cmd":"psql"}`,
		"not strings":      `{"Cmd":["psql",1]}`,
		"cat":              `{"Cmd":["cat","/etc/shadow"]}`,
		"a path":           `{"Cmd":["/bin/sh","-c","id"]}`,
		"relative path":    `{"Cmd":["./psql"]}`,
		"sh bare":          `{"Cmd":["sh"]}`,
		"sh other flag":    `{"Cmd":["sh","-i"]}`,
		"bash script file": `{"Cmd":["bash","/tmp/x.sh"]}`,
		"env on psql":      `{"Cmd":["psql"],"Env":["LD_PRELOAD=/tmp/x.so"]}`,
		"workdir":          `{"Cmd":["psql"],"WorkingDir":"/tmp"}`,
		"rm anything":      `{"Cmd":["rm","-rf","/"]}`,
		"rm outside":       `{"Cmd":["rm","-f","--","/etc/passwd"]}`,
		"rm traversal":     `{"Cmd":["rm","-f","--","/walarchive/../etc/passwd"]}`,
		"rm nested":        `{"Cmd":["rm","-f","--","/walarchive/a/b"]}`,
		"rm the dir":       `{"Cmd":["rm","-f","--","/walarchive/"]}`,
		"rm no files":      `{"Cmd":["rm","-f","--"]}`,
		"spelled apart":    `{"cmd":["psql"],"Cmd":["cat"]}`,
	} {
		if err := CheckExecCommand([]byte(body), false); err == nil {
			t.Errorf("%s allowed", name)
		}
	}
}

// A tenant container is the customer's code: its readiness probe is the only thing run in it.
func TestCheckExecCommandIntoAnAppTakesOnlyTheProbe(t *testing.T) {
	if err := CheckExecCommand([]byte(`{"Cmd":["`+AppProbePath+`","http","8080","/health"]}`), true); err != nil {
		t.Fatalf("probe refused: %v", err)
	}
	for _, body := range []string{
		`{"Cmd":["psql"]}`, `{"Cmd":["sh","-c","id"]}`, `{"Cmd":["/.excalibase/probe-other"]}`,
		`{"Cmd":["` + AppProbePath + `"],"Env":["A=1"]}`,
	} {
		if err := CheckExecCommand([]byte(body), true); err == nil {
			t.Errorf("%s allowed in an app container", body)
		}
	}
}

func TestExecIntoAnAppContainerIsRefusedByTheProxyUnlessItIsTheProbe(t *testing.T) {
	engine, proxy := newProxy(t)
	engine.containers["excalibase-p1-app"] = map[string]string{"excalibase.managed": "true", AppLabel: "a1"}
	engine.containers["excalibase-p1-job"] = map[string]string{"excalibase.managed": "true", "excalibase.component": "predeploy"}
	if resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-app/exec", `{"Cmd":["sh","-c","id"]}`); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("shell in an app container = %d, want refused", resp.StatusCode)
	}
	if resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-job/exec", `{"Cmd":["psql"]}`); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("psql in a component container = %d, want refused", resp.StatusCode)
	}
	if resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-app/exec", `{"Cmd":["`+AppProbePath+`","tcp","8080"]}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("probe in an app container = %d, want forwarded", resp.StatusCode)
	}
	if resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/exec", `{"Cmd":["cat","/etc/shadow"]}`); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cat in a database container = %d, want refused", resp.StatusCode)
	}
}
