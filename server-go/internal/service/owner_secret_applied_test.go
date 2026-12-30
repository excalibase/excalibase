package service

import (
	"context"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgscram"
)

// CloudNativePG re-applies the owner Secret's password moments after the Secret
// changes, under a new SCRAM salt. The DocumentDB gateway reads the salt when a
// login starts and checks the proof later, so a login that straddles the
// re-hash is refused. A reset answers only once that re-hash is behind it (EXC-1174).

// probesBeforeApply is how many reads of the stored password see it before the operator acts.
const probesBeforeApply = 3

// hexLiteral is one value as sqlTextLiteral writes it.
var hexLiteral = regexp.MustCompile(`decode\('([0-9a-f]+)', 'hex'\)`)

// ownerRoleSim is the owner role and the CloudNativePG instance manager that keeps it on the Secret.
type ownerRoleSim struct {
	t            *testing.T
	h            *rotationHarness
	verifier     string
	seenPassword string
	pending      int
	operatorDown bool
	// stale is a Secret the operator read before the reset changed it and applies late.
	stale      string
	unreadable bool
	reads      int
	rehashes   int
}

func newOwnerRoleSim(t *testing.T, bootstrap map[string]any) *ownerRoleSim {
	t.Helper()
	h := oneTimeHarness(t)
	h.seedOwnerSecret(rotOwner, "generated-at-create")
	cluster := h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"]
	if bootstrap != nil {
		cluster.Object["spec"] = map[string]any{"bootstrap": bootstrap}
	}
	sim := &ownerRoleSim{t: t, h: h, seenPassword: "generated-at-create"}
	sim.hash("generated-at-create")
	h.kube.ExecAnswer = sim.answer
	h.kube.ExecAnswerStdin = sim.alter
	h.kube.ExecOutput = map[string]string{}
	h.svc.ownerApply = ownerApplyWait{timeout: 500 * time.Millisecond, poll: time.Millisecond}
	return sim
}

func appBootstrap() map[string]any {
	return map[string]any{"initdb": map[string]any{"database": "app", "owner": rotOwner}}
}

func (s *ownerRoleSim) hash(password string) {
	verifier, err := pgscram.Verifier(password)
	if err != nil {
		s.t.Fatalf("hash: %v", err)
	}
	s.verifier = verifier
}

// alter takes what is streamed on stdin: the read of the stored password, and the reset's own ALTER ROLE of the
// owner with its values in hex.
func (s *ownerRoleSim) alter(statement string) (string, error) {
	if strings.Contains(statement, "rolpassword") {
		return s.answer([]string{statement})
	}
	var values []string
	for _, match := range hexLiteral.FindAllStringSubmatch(statement, -1) {
		decoded, err := hex.DecodeString(match[1])
		if err != nil {
			s.t.Fatalf("decode a literal: %v", err)
		}
		values = append(values, string(decoded))
	}
	if len(values) >= 2 && values[0] == rotOwner && strings.HasPrefix(values[1], scramPrefix) {
		s.verifier = values[1]
	}
	return "ALTER ROLE", nil
}

// answer serves the read of the stored password, and lets the operator act on a changed Secret.
func (s *ownerRoleSim) answer(cmd []string) (string, error) {
	if !strings.Contains(strings.Join(cmd, " "), "rolpassword") {
		return "ALTER ROLE", nil
	}
	s.reads++
	if s.unreadable {
		return "", errors.New("exec timed out")
	}
	password := string(s.h.kube.Secrets[rotAppSecret]["password"])
	if password != s.seenPassword && !s.operatorDown {
		s.seenPassword, s.pending = password, probesBeforeApply
	}
	if s.pending > 0 {
		s.pending--
		if s.pending == 1 && s.stale != "" {
			s.hash(s.stale)
		}
		if s.pending == 0 {
			s.hash(password)
			s.rehashes++
		}
	}
	return s.verifier + "\n", nil
}

func (s *ownerRoleSim) reset(t *testing.T) {
	t.Helper()
	if _, err := s.h.svc.RotateCredentialsTo(context.Background(), rotProject, chosenOwnerPassword); err != nil {
		t.Fatalf("rotate: %v", err)
	}
}

func TestAResetAnswersOnlyAfterCloudNativePGHasReappliedThePassword(t *testing.T) {
	sim := newOwnerRoleSim(t, appBootstrap())
	sim.reset(t)
	if sim.rehashes != 1 {
		t.Fatalf("the reset answered with the operator's re-hash still to come (%d re-hashes)", sim.rehashes)
	}
}

func TestAResetOfARestoredClusterWaitsToo(t *testing.T) {
	sim := newOwnerRoleSim(t, map[string]any{"recovery": map[string]any{"database": "app", "owner": rotOwner}})
	sim.reset(t)
	if sim.rehashes != 1 {
		t.Fatalf("the reset did not wait on a restored cluster (%d re-hashes)", sim.rehashes)
	}
}

func TestAResetIsNotAnsweredWhileTheOldPasswordIsOnTheRole(t *testing.T) {
	sim := newOwnerRoleSim(t, appBootstrap())
	sim.stale = "generated-at-create"
	sim.reset(t)
	if !pgscram.Matches(sim.verifier, chosenOwnerPassword) {
		t.Fatal("the reset answered while the role held the old password, applied late by the operator")
	}
}

func TestAResetStillSucceedsWhenTheOperatorNeverReapplies(t *testing.T) {
	sim := newOwnerRoleSim(t, appBootstrap())
	sim.operatorDown = true
	started := time.Now()
	sim.reset(t)
	if waited := time.Since(started); waited < sim.h.svc.ownerApply.timeout {
		t.Errorf("the reset gave up after %s, before the bound", waited)
	}
	if got := sim.h.currentOwnerPassword(t); got != chosenOwnerPassword {
		t.Errorf("the password that works was not filed")
	}
}

func TestAResetDoesNotWaitWhereNothingReappliesThePassword(t *testing.T) {
	for name, bootstrap := range map[string]map[string]any{
		"a promoted replica":                 {"pg_basebackup": map[string]any{"source": "primary"}},
		"a cluster naming no owner database": {"recovery": map[string]any{"source": "archive"}},
	} {
		t.Run(name, func(t *testing.T) {
			sim := newOwnerRoleSim(t, bootstrap)
			sim.reset(t)
			if sim.reads != 0 {
				t.Errorf("read the stored password %d times for a cluster that never re-applies it", sim.reads)
			}
		})
	}
}

func TestAResetToTheSecretsOwnPasswordDoesNotWait(t *testing.T) {
	sim := newOwnerRoleSim(t, appBootstrap())
	sim.h.seedOwnerSecret(rotOwner, chosenOwnerPassword)
	sim.seenPassword = chosenOwnerPassword
	sim.reset(t)
	if sim.reads != 0 {
		t.Errorf("an unchanged Secret is never re-applied, yet the reset waited (%d reads)", sim.reads)
	}
}

func TestAResetStillSucceedsWhenTheStoredPasswordCannotBeRead(t *testing.T) {
	sim := newOwnerRoleSim(t, appBootstrap())
	sim.unreadable = true
	sim.reset(t)
	if got := string(sim.h.kube.Secrets[rotAppSecret]["password"]); got != chosenOwnerPassword {
		t.Errorf("the owner Secret was not updated")
	}
}
