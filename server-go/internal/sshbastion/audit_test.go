package sshbastion

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// waitForReport waits until the sink has a report for session id.
func waitForReport(t *testing.T, h *harness, id string) CloseReport {
	t.Helper()
	var found CloseReport
	ok := eventually(func() bool {
		for _, report := range h.reports.sent() {
			if report.SessionID == id {
				found = report
				return true
			}
		}
		return false
	})
	if !ok {
		t.Fatalf("no report for %s; sent %+v", id, h.reports.sent())
	}
	return found
}

// A forward that ends is reported with what it carried each way.
func TestAClosedForwardIsReportedWithItsByteCounts(t *testing.T) {
	h := startBastion(t, allowAll())
	ch := mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
	echoRoundTrip(t, ch, "hello")
	echoRoundTrip(t, ch, "abc")
	_ = ch.Close()
	got := waitForReport(t, h, testSessionID)
	// mustForward's own "ping" and the two messages, each echoed back.
	want := CloseReport{SessionID: testSessionID, BytesIn: 12, BytesOut: 12, Reason: reasonClosed}
	if got != want {
		t.Fatalf("report %+v, want %+v", got, want)
	}
}

func TestBytesAreCountedPerDirection(t *testing.T) {
	addr := startTCPBackend(t, func(conn net.Conn) {
		defer conn.Close()
		buf := make([]byte, 2)
		_, _ = conn.Read(buf)
		_, _ = conn.Write([]byte("0123456789"))
	})
	h, ch := openTCPForward(t, addr)
	if _, err := ch.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 10)
	if _, err := io.ReadFull(ch, buf); err != nil {
		t.Fatal(err)
	}
	_ = ch.Close()
	got := waitForReport(t, h, testSessionID)
	if got.BytesIn != 2 || got.BytesOut != 10 {
		t.Fatalf("in=%d out=%d, want in=2 (client to database) out=10", got.BytesIn, got.BytesOut)
	}
}

func TestAForwardClosedForIdlingIsReportedAsIdle(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.ForwardIdleTimeout = 100 * time.Millisecond }))
	mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
	if got := waitForReport(t, h, testSessionID); got.Reason != reasonIdle {
		t.Fatalf("reason %q, want %q", got.Reason, reasonIdle)
	}
}

// An open the control plane allowed but the bastion then refused still has
// an open session row; it is released, or it would count against the user and
// the project until a recheck found it.
func TestAnOpenRefusedAfterItsGrantIsReleased(t *testing.T) {
	t.Run("dial failed", func(t *testing.T) {
		h := startBastion(t, allowAll())
		h.dialer.fail = errors.New("connection refused")
		_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDA))
		assertOpenRejected(t, err, ssh.ConnectionFailed)
		if got := waitForReport(t, h, testSessionID); got.Reason != reasonDialFailed || got.BytesIn != 0 || got.BytesOut != 0 {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("user channel cap", func(t *testing.T) {
		first, second := grantFor("user-1", "proj-aaaaaaaaaa"), grantFor("user-1", "proj-bbbbbbbbbb")
		second.SessionID = sessionID(2)
		h := startUserBastion(t, map[string]Grant{keyIDA: first, keyIDB: second}, func(c *Config) { c.MaxChannelsPerUser = 1 })
		mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
		_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDB))
		assertOpenRejected(t, err, ssh.ResourceShortage)
		if got := waitForReport(t, h, second.SessionID); got.Reason != reasonChannelCap {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("project channel cap", func(t *testing.T) {
		first, second := grantFor("user-1", "proj-aaaaaaaaaa"), grantFor("user-2", "proj-aaaaaaaaaa")
		h := startUserBastion(t, map[string]Grant{keyIDA: first, keyIDB: second}, func(c *Config) { c.MaxChannelsPerProject = 1 })
		mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
		_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDB))
		assertOpenRejected(t, err, ssh.ResourceShortage)
		if got := waitForReport(t, h, second.SessionID); got.Reason != reasonChannelCap {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("grant without an owner", func(t *testing.T) {
		auth := allowAll()
		auth.grant.UserID = ""
		h := startBastion(t, auth)
		_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDA))
		assertOpenRejected(t, err, ssh.Prohibited)
		if got := waitForReport(t, h, testSessionID); got.Reason != reasonBadGrant {
			t.Fatalf("report %+v", got)
		}
	})
}

// A refusal before any grant has no session to release, and a session id
// the control plane would not take is never dialled: without a well-formed id
// the tunnel could not be audited.
func TestAGrantWithAMalformedSessionIDIsRefusedAndNotReported(t *testing.T) {
	for name, id := range map[string]string{"empty": "", "old shape": "sess-1", "injection": testSessionID + "\n{}"} {
		t.Run(name, func(t *testing.T) {
			auth := allowAll()
			auth.grant.SessionID = id
			h := startBastion(t, auth)
			_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDA))
			assertOpenRejected(t, err, ssh.Prohibited)
			if h.dialer.dialCount() != 0 {
				t.Fatal("dialled")
			}
			time.Sleep(50 * time.Millisecond)
			if got := h.reports.sent(); len(got) != 0 {
				t.Fatalf("reported %+v", got)
			}
		})
	}
}

func TestARefusalBeforeAGrantIsNotReported(t *testing.T) {
	h := startBastion(t, &fakeAuthorizer{grant: Grant{Reason: "forbidden"}})
	_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDA))
	assertOpenRejected(t, err, ssh.Prohibited)
	time.Sleep(50 * time.Millisecond)
	if got := h.reports.sent(); len(got) != 0 {
		t.Fatalf("reported %+v", got)
	}
}

// A control plane that has stopped taking reports costs a forward nothing:
// opens and closes go on, and the lost reports are counted.
func TestAStuckReportSinkNeitherBlocksForwardsNorGrowsWithoutBound(t *testing.T) {
	sink := &fakeSink{block: make(chan struct{})}
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) {
		c.Reports = sink
		c.ReportQueueSize = 2
	}))
	// Registered after the bastion's, so it runs first and shutdown can send.
	t.Cleanup(func() { close(sink.block) })
	client := h.login(t, newEd25519Signer(t), keyIDA)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 8 {
			ch, err := openForwardChannel(client)
			if err != nil {
				return
			}
			_ = ch.Close()
		}
	}()
	select {
	case <-done:
	case <-time.After(waitLimit):
		t.Fatal("forwards stalled behind a stuck report sink")
	}
	if !eventually(func() bool { return h.server.Stats().DroppedReports > 0 }) {
		t.Fatalf("dropped reports = %d", h.server.Stats().DroppedReports)
	}
}

// Every field that came from the client or the control plane is escaped and
// cut short in the logs, so no value can forge a log line or field.
func TestLoggedFieldsFromOutsideAreEscaped(t *testing.T) {
	const forged = "x\n{\"level\":\"ERROR\",\"msg\":\"forged\"}\x00"
	auth := allowAll()
	auth.grant.ProjectID = "proj-abcdefghij" + forged + strings.Repeat("z", 100)
	auth.grant.Engine = "postgres" + forged
	h := startBastion(t, auth)
	ch := mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
	_ = ch.Close()
	waitForReport(t, h, testSessionID)
	h.dialer.fail = errors.New("dial tcp " + forged)
	_, _ = openForwardChannel(h.login(t, newEd25519Signer(t), keyIDB))
	want := map[string]string{"project_id": logField(auth.grant.ProjectID), "engine": logField(auth.grant.Engine)}
	seen := 0
	for _, entry := range logEntries(t, h.logs.String()) {
		for key, value := range entry {
			text, _ := value.(string)
			if !printableASCII(text) {
				t.Errorf("field %s logged with a control or non-ASCII byte: %q", key, text)
			}
			if escaped, checked := want[key]; checked {
				seen++
				if text != escaped {
					t.Errorf("field %s = %q, want %q", key, text, escaped)
				}
			}
		}
	}
	if seen < 3 {
		t.Fatalf("the grant's fields were logged %d times: %s", seen, h.logs.String())
	}
}

func logEntries(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	scanner := bufio.NewScanner(strings.NewReader(logs))
	for scanner.Scan() {
		var entry map[string]any
		if json.Unmarshal(scanner.Bytes(), &entry) != nil {
			t.Fatalf("not one JSON entry per line: %q", scanner.Text())
		}
		entries = append(entries, entry)
	}
	return entries
}

func printableASCII(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

// No log line carries the host key or a credential.
func TestLogsCarryNoSecret(t *testing.T) {
	h := startBastion(t, allowAll())
	ch := mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
	echoRoundTrip(t, ch, "SELECT 'secret-payload'")
	_ = ch.Close()
	waitForReport(t, h, testSessionID)
	logs := h.logs.String()
	for _, secret := range []string{"secret-payload", base64.StdEncoding.EncodeToString(h.hostPrivate.Seed()), "PRIVATE KEY"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("logs carry %q: %s", secret, logs)
		}
	}
}
