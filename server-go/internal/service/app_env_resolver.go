package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// AppEnvResolver reads, at deploy time, the values an app's variables point
// at. A database reference resolves to the project's runtime login, never the
// platform's excalibase_app role and, while the runtime login is on, never the
// owner's: that login can create and change logins on Postgres 16 and later
// (EXC-765).
type AppEnvResolver struct {
	vault     vaultclient.VaultClient
	instances storage.InstanceStore
	flags     features.Flags
	// databases finds the other databases of the project's container; nil gives an app its project's own only.
	databases *AppDatabases
	// secrets reads the authorities of databases on Kubernetes; nil without a cluster to read from.
	secrets secretReader
}

// SetFeatures gives the resolver the dark-feature switches it consults.
func (r *AppEnvResolver) SetFeatures(flags features.Flags) { r.flags = flags }

// SetAppDatabases lets a reference name another database of the app's project container (EXC-946).
func (r *AppEnvResolver) SetAppDatabases(databases *AppDatabases) { r.databases = databases }

var _ k8s.Resolver = (*AppEnvResolver)(nil)

func NewAppEnvResolver(vault vaultclient.VaultClient, instances storage.InstanceStore) *AppEnvResolver {
	return &AppEnvResolver{vault: vault, instances: instances}
}

var errNoVault = errors.New("no vault is configured to read it from")

type databaseLogin struct {
	host, port, database, username, password, sslMode string
	// serverCA is a MySQL server's CA, which its clients verify it with.
	serverCA string
	mysql    bool
}

func (r *AppEnvResolver) ResolveReference(projectID string, ref apphost.ResolvedReference) (string, error) {
	if ref.Scope != apphost.ScopeInternal {
		return "", domain.Say("only the in-cluster database address can be given to a container")
	}
	if ref.Target.SourceKind != apphost.SourceDatabase {
		return "", fmt.Errorf("unknown source kind %q", ref.Target.SourceKind)
	}
	login, err := r.databaseLogin(projectID, ref.Target.SourceName)
	if err != nil {
		return "", err
	}
	if login.mysql {
		return login.mysqlVariable(ref.Target.Variable)
	}
	switch ref.Target.Variable {
	case "DATABASE_URL":
		return login.url(), nil
	case "PGHOST":
		return login.host, nil
	case "PGPORT":
		return login.port, nil
	case "PGDATABASE":
		return login.database, nil
	case "PGUSER":
		return login.username, nil
	case "PGPASSWORD":
		return login.password, nil
	default:
		return "", domain.Say(fmt.Sprintf("a database exposes no variable %q", ref.Target.Variable))
	}
}

// appDatabase is the database an app of the project names; an empty name is the project's own.
func (r *AppEnvResolver) appDatabase(projectID, databaseName string) (*domain.DatabaseInstance, error) {
	inst, err := r.instances.FindByProjectID(projectID)
	if err != nil {
		log.Printf("app env: look up project %s: %v", projectID, err)
		return nil, domain.Say("could not look up the project's database")
	}
	if inst == nil || inst.NoDatabase || inst.DatabaseName == "" {
		return nil, domain.Say("the project has no database")
	}
	// With the container's databases wired, every name goes through them, so a name the first database
	// shares with another is refused at deploy too.
	if databaseName != "" && (r.databases != nil || inst.DatabaseName != databaseName) {
		return r.containerDatabase(projectID, databaseName)
	}
	return inst, nil
}

func (r *AppEnvResolver) databaseLogin(projectID, databaseName string) (databaseLogin, error) {
	if databaseName == "" {
		return databaseLogin{}, domain.Say(`the project has no database named ""`)
	}
	inst, err := r.appDatabase(projectID, databaseName)
	if err != nil {
		return databaseLogin{}, err
	}
	if domain.IsNotServable(inst.Status) || domain.IsBuildingStatus(inst.Status) {
		return databaseLogin{}, domain.Say(fmt.Sprintf("the project's database is not available (%s)", inst.Status))
	}
	if inst.SSLMode == "" {
		return databaseLogin{}, domain.Say("the project's database has no TLS setting recorded")
	}
	if r.vault == nil {
		return databaseLogin{}, errNoVault
	}
	role := roleRuntime
	record, err := r.vault.Get(vaultCredentialPath(inst.ProjectID, role))
	if errors.Is(err, vault.ErrNotFound) && role == roleRuntime {
		log.Printf("app env: database %s has no runtime login filed yet", inst.ProjectID)
		return databaseLogin{}, domain.Say("the project's database login for apps is still being created; deploy again in a few minutes")
	}
	if err != nil {
		log.Printf("app env: read %s login for %s: %v", role, inst.ProjectID, err)
		return databaseLogin{}, domain.Say("could not read the project's database login")
	}
	login := databaseLogin{
		host: record["host"], port: record["port"], database: record["database"],
		username: record["username"], password: record["password"], sslMode: inst.SSLMode,
		serverCA: record[domain.CredentialServerCAKey], mysql: domain.IsMySQLRecord(record),
	}
	for field, value := range map[string]string{
		"host": login.host, "port": login.port, "database": login.database,
		"username": login.username, "password": login.password,
	} {
		if value == "" {
			return databaseLogin{}, fmt.Errorf("the stored database login has no %s", field)
		}
	}
	return login, nil
}

// containerDatabase is another database of the app's project container, by its database name or its id.
func (r *AppEnvResolver) containerDatabase(projectID, databaseName string) (*domain.DatabaseInstance, error) {
	if r.databases == nil {
		return nil, domain.Say(fmt.Sprintf("the project has no database named %q", databaseName))
	}
	inst, err := r.databases.Find(context.Background(), projectID, databaseName)
	if errors.Is(err, ErrDatabaseNameAmbiguous) {
		return nil, domain.Say(fmt.Sprintf("more than one database of the project is named %q; choose the database again in the app's variables", databaseName))
	}
	if err != nil {
		log.Printf("app env: look up database %q of project %s: %v", databaseName, projectID, err)
		return nil, domain.Say("could not look up the project's database")
	}
	if inst == nil {
		return nil, domain.Say(fmt.Sprintf("the project has no database named %q", databaseName))
	}
	return inst, nil
}

// mysqlVariable is one variable of a MySQL database (ADR 0041).
func (l databaseLogin) mysqlVariable(variable string) (string, error) {
	switch variable {
	case "DATABASE_URL":
		return domain.MySQLURL(l.host, l.port, l.username, l.password, l.database), nil
	case "MYSQL_HOST":
		return l.host, nil
	case "MYSQL_PORT":
		return l.port, nil
	case "MYSQL_DATABASE":
		return l.database, nil
	case "MYSQL_USER":
		return l.username, nil
	case "MYSQL_PASSWORD":
		return l.password, nil
	case "MYSQL_SSL_CA":
		if l.serverCA == "" {
			return "", domain.Say("the stored database login carries no server CA")
		}
		return l.serverCA, nil
	default:
		return "", domain.Say(fmt.Sprintf("a MySQL database exposes no variable %q", variable))
	}
}

func (l databaseLogin) url() string {
	u := url.URL{
		Scheme:   "postgresql",
		User:     url.UserPassword(l.username, l.password),
		Host:     net.JoinHostPort(l.host, l.port),
		Path:     "/" + l.database,
		RawQuery: url.Values{"sslmode": {l.sslMode}}.Encode(),
	}
	return u.String()
}

// ResolveSecret reads the value at the app's own vault entry. The prefix is
// checked again here, since this read happens with the platform's authority.
func (r *AppEnvResolver) ResolveSecret(projectID string, ref apphost.SecretRef) (string, error) {
	if !strings.HasPrefix(ref.Path, "projects/"+projectID+"/apps/") {
		return "", errors.New("the secret is not one of this project's app secrets")
	}
	if r.vault == nil {
		return "", errNoVault
	}
	record, err := r.vault.Get(ref.Path)
	if err != nil {
		log.Printf("app env: read secret %s: %v", ref.Path, err)
		return "", domain.Say("no value is stored")
	}
	if record[ref.Key] == "" {
		return "", domain.Say("no value is stored")
	}
	return record[ref.Key], nil
}

// ResolveShared reads one of the project's shared variables, for a ${{ shared.NAME }} in an app's
// variable. The vault path is built from the project id alone, so an app reaches only its own
// project's variables. A name with no variable is apphost.ErrSharedVariableUnknown; a vault that
// fails is a different error, so a deploy says which.
func (r *AppEnvResolver) ResolveShared(projectID, name string) (string, error) {
	if r.vault == nil {
		return "", errNoVault
	}
	value, err := sharedvars.NewReader(r.vault).Get(projectID, name)
	switch {
	case errors.Is(err, sharedvars.ErrNotFound):
		return "", apphost.ErrSharedVariableUnknown
	case err != nil:
		log.Printf("app env: read shared variable %q of project %s: %v", name, projectID, err)
		return "", domain.Say("could not read the project's shared variables")
	}
	return value, nil
}
