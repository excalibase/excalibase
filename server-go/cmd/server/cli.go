package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	k8sunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// unlockCLIVault opens the vault for a command. An install whose server opens its own vault (single host,
// automatic unseal) never gave its operator a share, so the command opens it with the server's key, which
// whoever can run the command can read. Everywhere else the operator is asked for the shares (EXC-1188).
func unlockCLIVault(v *vault.Vault, cfg config.AppConfig, readSecret func(prompt string) (string, error)) error {
	if !v.Initialized() {
		return fmt.Errorf("vault is not initialized — start the server first")
	}
	if !v.Sealed() {
		return nil
	}
	if localVaultNeedsAutoReady(cfg) {
		err := vault.EnsureReady(v, cfg.StoragePath+"/unseal.key", config.VaultUnsealKey())
		if err == nil && !v.Sealed() {
			return nil
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		// The server's key was one share of several, or a stale one: the operator's shares start afresh.
		v.ResetUnseal()
	}
	return unsealVaultInteractive(v, readSecret)
}

// unlockCLIVaultAsConfigured reads the unseal settings the server reads, then opens the vault.
func unlockCLIVaultAsConfigured(v *vault.Vault, cfg config.AppConfig, readSecret func(prompt string) (string, error)) error {
	unseal, err := config.LoadVaultUnseal()
	if err != nil {
		return fmt.Errorf("unseal configuration: %w", err)
	}
	cfg.VaultUnseal = unseal
	return unlockCLIVault(v, cfg, readSecret)
}

// unsealVaultInteractive prompts for Shamir shares, never echoed, and unseals the vault.
func unsealVaultInteractive(v *vault.Vault, readSecret func(prompt string) (string, error)) error {
	fmt.Println("\nVault is sealed. Enter unseal shares to proceed.")
	fmt.Println("(Press Ctrl+C to cancel)")

	for i := 1; ; i++ {
		share, err := readSecret(fmt.Sprintf("Share %d: ", i))
		if err != nil {
			return fmt.Errorf("input cancelled: %w", err)
		}
		share = strings.TrimSpace(share)
		if share == "" {
			return fmt.Errorf("empty share")
		}

		progress, err := v.Unseal(share)
		if err != nil {
			return fmt.Errorf("unseal failed: %w", err)
		}
		if progress.Done {
			break
		}
		fmt.Printf("  Progress: %d/%d\n", progress.Progress, progress.Threshold)
	}

	if v.Sealed() {
		return fmt.Errorf("vault still sealed after providing shares")
	}

	fmt.Println("Vault unsealed successfully.")
	fmt.Println()
	return nil
}

// openPlatformStoreCLI opens the platform store and the vault that lives on it;
// opening the vault is the command's proof of authority. Exits the process on
// any failure; callers own closing the store.
func openPlatformStoreCLI(cfg config.AppConfig, dbURL string) *pgstore.Store {
	sqlStore, err := pgstore.New(dbURL)
	if err != nil {
		log.Fatalf("Open database: %v", err)
	}
	v, err := openVaultOnPlatformDB(sqlStore)
	if err != nil {
		sqlStore.Close()
		log.Fatalf("Open vault: %v", err)
	}
	if err := unlockCLIVaultAsConfigured(v, cfg, readSecretFromTerminal(os.Stdin)); err != nil {
		sqlStore.Close()
		log.Fatalf("Vault: %v", err)
	}
	return sqlStore
}

// resetPasswordCLI handles the `reset-password` subcommand.
func resetPasswordCLI() {
	fs := flag.NewFlagSet("reset-password", flag.ExitOnError)
	username := fs.String("username", "admin", "Username to reset password for")
	dbURL := fs.String("db", "", "PostgreSQL connection string (default: from PLATFORM_DB_URL env)")
	fs.Parse(os.Args[2:])

	cfg := config.Load()
	if *dbURL == "" {
		*dbURL = cfg.PlatformDBURL
	}

	sqlStore := openPlatformStoreCLI(cfg, *dbURL)
	defer sqlStore.Close()

	if err := runPasswordReset(context.Background(), sqlStore, *username, os.Stdout); err != nil {
		log.Fatalf("Reset password: %v", err)
	}
}

// passwordResetStore is what reset-password reads and writes.
type passwordResetStore interface {
	auth.CredentialTokens
	DropStudioMFAChallenges(ctx context.Context, userID string) error
	FindUserByUsername(ctx context.Context, username string) (*domain.User, error)
	UpdateUserPassword(ctx context.Context, username, passwordHash string) error
}

// runPasswordReset gives the account a new random password, prints it and ends what the old one opened, as the
// mailed reset does: every session, every access key and any two-step sign-in half done. These are rows of the platform database, so every copy of the server refuses them from then on.
func runPasswordReset(ctx context.Context, store passwordResetStore, username string, out io.Writer) error {
	user, err := store.FindUserByUsername(ctx, username)
	if err != nil {
		return storage.ReadFailed(fmt.Sprintf("user %q", username), err)
	}
	if user == nil {
		return fmt.Errorf("user %q not found", username)
	}
	passBytes := make([]byte, 16)
	if _, err := rand.Read(passBytes); err != nil {
		return fmt.Errorf("generate password: %w", err)
	}
	newPassword := hex.EncodeToString(passBytes)
	hash, err := auth.HashPassword(context.Background(), newPassword)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	if err := store.UpdateUserPassword(ctx, user.Username, hash); err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	_, _ = fmt.Fprintf(out, `=== PASSWORD RESET ===
  Username: %s
  Password: %s
  Login at POST /api/auth/login (send X-Return-Session-Token: true to get the token in the body)
======================

Store this password securely. It will not be shown again.
`, user.Username, newPassword)
	// After the update, so a sign-in with the old password in between is ended too.
	revoked, err := auth.EndCredentials(ctx, store, user.ID, auth.CredentialSweep{AccessKeys: true})
	if err != nil {
		return fmt.Errorf("the password is changed but older sessions or access keys still work; run reset-password again: %w", err)
	}
	if err := store.DropStudioMFAChallenges(ctx, user.ID); err != nil {
		return fmt.Errorf("the password is changed but a two-step sign-in half done with the old one is still open; run reset-password again: %w", err)
	}
	_, _ = fmt.Fprintf(out, "Every older session of this account has been signed out and %d access key(s) revoked.\n", revoked)
	return nil
}

// discoveredInstance holds data about a CNPG cluster found during namespace scan.
type discoveredInstance struct {
	ProjectID string
	Namespace string
	Host      string
	Port      int
	DBName    string
	Status    string
	InStore   bool
}

// recoverInstancesCLI handles the `recover-instances` subcommand.
func recoverInstancesCLI() {
	fs := flag.NewFlagSet("recover-instances", flag.ExitOnError)
	dbURL := fs.String("db", "", "PostgreSQL connection string (default: from PLATFORM_DB_URL env)")
	dryRun := fs.Bool("dry-run", false, "Show what would be recovered without writing")
	nsPrefix := fs.String("prefix", "excalibase-", "Namespace prefix to scan")
	fs.Parse(os.Args[2:])

	cfg := config.Load()
	if *dbURL == "" {
		*dbURL = cfg.PlatformDBURL
	}

	sqlStore := openPlatformStoreCLI(cfg, *dbURL)
	defer sqlStore.Close()

	ctx := context.Background()
	users, _ := sqlStore.FindAllUsers(ctx)
	if len(users) == 0 {
		fmt.Println("No admin users found. Bootstrapping admin account...")
		if err := auth.Bootstrap(ctx, sqlStore); err != nil {
			log.Fatalf("Bootstrap admin: %v", err)
		}
	}

	k8sClient, err := k8s.NewClient()
	if err != nil {
		log.Fatalf("K8s client: %v", err)
	}

	namespaces, err := k8sClient.ListNamespaces(ctx, *nsPrefix)
	if err != nil {
		log.Fatalf("List namespaces: %v", err)
	}
	if len(namespaces) == 0 {
		fmt.Printf("No namespaces found with prefix '%s'\n", *nsPrefix)
		return
	}

	existing, _ := sqlStore.FindAll()
	existingMap := buildExistingMap(existing)
	discovered := scanNamespacesForClusters(ctx, k8sClient, namespaces, existingMap)

	newCount, orphanCount := printRecoverySummary(discovered, existing)
	fmt.Printf("\nSummary: %d found, %d new, %d orphaned\n", len(discovered), newCount, orphanCount)

	if newCount == 0 {
		fmt.Println("Nothing to recover.")
		return
	}
	if *dryRun {
		fmt.Println("\nDry run — no changes made. Remove --dry-run to recover.")
		return
	}

	fmt.Printf("\nRecover %d instance(s)? [y/N]: ", newCount)
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() || strings.ToLower(strings.TrimSpace(scanner.Text())) != "y" {
		fmt.Println("Cancelled.")
		return
	}

	saveRecoveredInstances(sqlStore, discovered)
	fmt.Println("\nRecovery complete. Vault credentials should still be intact.")
	fmt.Println("If vault credentials are missing, re-store them via:")
	fmt.Println("  curl -X PUT /api/vault/secrets/projects/<project>/credentials/excalibase_app")
}

// buildExistingMap converts a slice of instances to a lookup map by ProjectID.
func buildExistingMap(existing []*domain.DatabaseInstance) map[string]*domain.DatabaseInstance {
	m := make(map[string]*domain.DatabaseInstance, len(existing))
	for _, inst := range existing {
		m[inst.ProjectID] = inst
	}
	return m
}

// scanNamespacesForClusters discovers CNPG clusters across the given namespaces.
func scanNamespacesForClusters(ctx context.Context, k8sClient k8s.KubeClient, namespaces []string, existingMap map[string]*domain.DatabaseInstance) []discoveredInstance {
	var discovered []discoveredInstance
	for _, ns := range namespaces {
		clusters, err := k8sClient.ListCRDs(ctx, k8s.CNPGClusterGVR, ns)
		if err != nil {
			fmt.Printf("  Warning: could not list clusters in %s: %v\n", ns, err)
			continue
		}
		for _, cluster := range clusters {
			d := buildDiscoveredInstance(ctx, k8sClient, ns, cluster, existingMap)
			discovered = append(discovered, d)
		}
	}
	return discovered
}

// buildDiscoveredInstance extracts metadata for a single CNPG cluster object.
func buildDiscoveredInstance(ctx context.Context, k8sClient k8s.KubeClient, ns string, cluster *k8sunstructured.Unstructured, existingMap map[string]*domain.DatabaseInstance) discoveredInstance {
	clusterName := cluster.GetName()
	phase, _, _ := unstructuredNestedString(cluster, "status", "phase")

	status := "ACTIVE"
	if phase != "" && phase != "Cluster in healthy state" {
		status = "PROVISIONING"
	}

	projectID := strings.TrimSuffix(clusterName, "-postgres")
	host := fmt.Sprintf("%s-rw.%s.svc.cluster.local", clusterName, ns)

	dbName := "app"
	secret, err := k8sClient.GetSecret(ctx, ns, clusterName+"-app")
	if err == nil && secret != nil {
		if d, ok := secret["dbname"]; ok {
			dbName = string(d)
		}
	}

	return discoveredInstance{
		ProjectID: projectID,
		Namespace: ns,
		Host:      host,
		Port:      5432,
		DBName:    dbName,
		Status:    status,
		InStore:   existingMap[projectID] != nil,
	}
}

// printRecoverySummary prints the scan results and returns (newCount, orphanCount).
func printRecoverySummary(discovered []discoveredInstance, existing []*domain.DatabaseInstance) (int, int) {
	fmt.Printf("\n=== RECOVERY SCAN ===\n")
	fmt.Printf("Scanned clusters, found %d CNPG instances\n\n", len(discovered))

	newCount := 0
	for _, d := range discovered {
		marker := "EXISTS"
		if !d.InStore {
			marker = "NEW"
			newCount++
		}
		fmt.Printf("  [%s] %s in %s (%s) — %s:%d/%s\n",
			marker, d.ProjectID, d.Namespace, d.Status, d.Host, d.Port, d.DBName)
	}

	discoveredMap := make(map[string]bool, len(discovered))
	for _, d := range discovered {
		discoveredMap[d.ProjectID] = true
	}
	orphanCount := 0
	for _, inst := range existing {
		if !discoveredMap[inst.ProjectID] {
			fmt.Printf("  [ORPHAN] %s — in store but not found in K8s\n", inst.ProjectID)
			orphanCount++
		}
	}
	return newCount, orphanCount
}

// saveRecoveredInstances inserts newly discovered instances into the store.
func saveRecoveredInstances(sqlStore *pgstore.Store, discovered []discoveredInstance) {
	flexNow := &domain.FlexTime{Time: time.Now()}
	for _, d := range discovered {
		if d.InStore {
			continue
		}
		port := d.Port
		orgID := strings.TrimSuffix(d.Namespace, "-"+d.ProjectID)
		inst := &domain.DatabaseInstance{
			ProjectID:    d.ProjectID,
			Infra:        domain.NewInfraNames(d.ProjectID),
			OrgID:        orgID,
			DBType:       domain.PostgreSQL,
			Tier:         domain.Free,
			Namespace:    d.Namespace,
			Host:         d.Host,
			ReadOnlyHost: domain.NewInfraNames(d.ProjectID).PostgresService("r") + "." + d.Namespace + ".svc.cluster.local",
			Port:         &port,
			DatabaseName: d.DBName,
			Username:     "app",
			SSLMode:      "require",
			Status:       d.Status,
			CurrentStage: domain.StageCompleted,
			CreatedAt:    flexNow,
			UpdatedAt:    flexNow,
		}
		if err := sqlStore.Create(inst); err != nil {
			fmt.Printf("  ERROR saving %s: %v\n", d.ProjectID, err)
		} else {
			fmt.Printf("  Recovered: %s\n", d.ProjectID)
		}
	}
}

// helper to read nested string from unstructured
func unstructuredNestedString(obj *k8sunstructured.Unstructured, fields ...string) (string, bool, error) {
	val, found, err := k8sunstructured.NestedString(obj.Object, fields...)
	return val, found, err
}

// printHelp prints CLI usage information.
func printHelp() {
	fmt.Print(helpText())
}

func helpText() string {
	return `Usage: excalibase-provisioning [command]

Commands:
  (none)              Start the HTTP server
  reset-password      Reset admin password; signs out its sessions and revokes its access keys (vault-gated)
  tenants             status | recreate <container|--all>: tenant containers holding NET_RAW (single host)
  app-registry        keys <key file> <public file> | check: the registry of built images (single host)
  recover-instances   Re-discover K8s clusters into the platform database (vault-gated)
  vault status        Show whether the running server's vault is sealed
  vault unseal        Unseal the running server's vault (prompts for the key)
  migrate             Run the platform migrations and exit (the pre-upgrade Job; exit 1 on failure)
  trust-backfill      Make accounts created before TRUST_GRANDFATHER_BEFORE full (vault-gated; run before FEATURE_LIMITEDTRIAL)
  help                Show this help
`
}
