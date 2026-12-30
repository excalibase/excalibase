package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/pgscram"
)

// CloudNativePG applies a changed owner Secret to the owner role a moment after
// the change, hashing the same password under a new SCRAM salt. A login that
// reads the salt and proves itself against it in two steps, as the DocumentDB
// gateway does, is refused if it straddles that second hash. So a password is
// handed out only once the hash is behind it (EXC-1174).

const (
	ownerApplyTimeout = 20 * time.Second
	ownerApplyPoll    = 200 * time.Millisecond
	scramPrefix       = "SCRAM-SHA-256$"
	// cnpgBaseBackupBootstrap is the Cluster's bootstrap by copying a running server.
	cnpgBaseBackupBootstrap = "pg_basebackup"
)

// ownerApplyWait is how long and how often a reset looks for the operator's re-hash; zero takes the defaults.
type ownerApplyWait struct{ timeout, poll time.Duration }

func (w ownerApplyWait) orDefaults() ownerApplyWait {
	if w.timeout == 0 {
		w.timeout = ownerApplyTimeout
	}
	if w.poll == 0 {
		w.poll = ownerApplyPoll
	}
	return w
}

// bootstrapsNamingAnOwner are the ways a cluster starts that make CloudNativePG
// keep the owner role on the owner Secret, when they name the database. A
// promoted replica names none.
var bootstrapsNamingAnOwner = []string{"initdb", "recovery", cnpgBaseBackupBootstrap}

func (s *ProvisioningService) clusterAppliesOwnerSecret(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return false, fmt.Errorf("read cluster of %s: %w", inst.ProjectID, err)
	}
	for _, method := range bootstrapsNamingAnOwner {
		database, _, _ := unstructured.NestedString(cluster.Object, "spec", "bootstrap", method, recordDatabaseKey)
		if database != "" {
			return true, nil
		}
	}
	return false, nil
}

// storedOwnerVerifier is what pg_authid holds for the role on the current primary.
func (s *ProvisioningService) storedOwnerVerifier(ctx context.Context, inst *domain.DatabaseInstance, username string) (string, error) {
	primary, err := clusterPrimary(ctx, s.k8sClient, inst)
	if err != nil {
		return "", err
	}
	query := "SELECT rolpassword FROM pg_authid WHERE rolname = ANY (" + textArraySQL([]string{username}) + ")"
	command := stdinProbeCommand(inst.DatabaseName)
	// psql exits 0 on half a script, so the answer counts only with the script's end.
	out, err := dbscript.Psql(ctx, query, func(ctx context.Context, script string) (string, error) {
		exec := s.roleSQLExecer(inst.Namespace, primary)
		return pastOwnersTimeout(ctx, exec, inst.DatabaseName, func(versionNum int) (string, error) {
			return exec(ctx, atVersion(command, inst.DatabaseName, versionNum), script)
		})
	})
	if err != nil {
		return "", fmt.Errorf("read the stored password of the owner: %w", withoutVerifiers(err))
	}
	verifier := strings.TrimSpace(out)
	if !strings.HasPrefix(verifier, scramPrefix) {
		return "", fmt.Errorf("the owner has no stored password")
	}
	return verifier, nil
}

// expectOwnerReapply is called before the owner Secret changes to password, and
// returns the wait to run after it. The wait never fails the caller: the role
// already holds the password and it has been proved, so what cannot be seen is
// logged and the password is still handed out.
func (s *ProvisioningService) expectOwnerReapply(ctx context.Context, inst *domain.DatabaseInstance,
	username, password string) func() {

	unseen := func(err error) {
		log.Printf("WARN: the password of %s is set, but the cluster's own re-apply of it was not seen, "+
			"so a login in the next moments may be refused once: %v", inst.ProjectID, err)
	}
	applies, err := s.clusterAppliesOwnerSecret(ctx, inst)
	if err != nil {
		unseen(err)
		return func() {}
	}
	if !applies {
		return func() {}
	}
	before, err := s.storedOwnerVerifier(ctx, inst, username)
	if err != nil {
		unseen(err)
		return func() {}
	}
	return func() {
		if err := s.awaitNewVerifier(ctx, inst, username, password, before); err != nil {
			unseen(err)
		}
	}
}

// awaitNewVerifier returns once the role holds a hash of password other than before.
func (s *ProvisioningService) awaitNewVerifier(ctx context.Context, inst *domain.DatabaseInstance,
	username, password, before string) error {

	wait := s.ownerApply.orDefaults()
	ctx, cancel := context.WithTimeout(ctx, wait.timeout)
	defer cancel()
	ticker := time.NewTicker(wait.poll)
	defer ticker.Stop()
	var readErr error
	for {
		verifier, err := s.storedOwnerVerifier(ctx, inst, username)
		if err == nil && verifier != before && pgscram.Matches(verifier, password) {
			return nil
		}
		readErr = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("no re-apply within %s: %w", wait.timeout, errors.Join(ctx.Err(), readErr))
		case <-ticker.C:
		}
	}
}
