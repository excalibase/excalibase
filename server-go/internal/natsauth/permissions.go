// Package natsauth models who may publish and subscribe on the platform's
// NATS bus: the subject allow-list and request/reply inbox each principal's
// client is configured with.
//
// Before EXC-324 every client shared one (or no) credential, so any
// per-tenant watcher pod — which runs inside the tenant namespace and is
// therefore reachable by tenant workloads — could subscribe to `cdc.>` and
// read every other tenant's change stream. The permission matrix below is
// the fix: a tenant watcher may publish only under its own project prefix
// and may subscribe to nothing except its own reply inbox.
package natsauth

import (
	"fmt"
	"regexp"
	"strings"
)

// Service principals. These are fixed names minted at platform bootstrap.
const (
	PrincipalGraphQL      = "svc-graphql"
	PrincipalProvisioning = "svc-provisioning"
)

// tenantWatcherPrefix names the per-project CDC watcher principal family;
// the full principal is tenantWatcherPrefix + projectID.
const tenantWatcherPrefix = "tenant-watcher:"

// Subjects the platform uses. Kept as constants so the matrix and the tests
// agree on one spelling.
const (
	subjectCDCAll      = "cdc.>"
	subjectPoliciesAll = "policies.>"
	// subjectSigningKeysChanged tells auth to reload its signing keys now (EXC-17).
	subjectSigningKeysChanged = "signing-keys.changed"
	// subjectWorkChanged tells the other servers of ours that a project's job was saved (EXC-1479).
	subjectWorkChanged = "work.changed"

	subjectJSInfo        = "$JS.API.INFO"
	subjectJSStreamAll   = "$JS.API.STREAM.>"
	subjectJSConsumerAll = "$JS.API.CONSUMER.>"
	subjectJSAckAll      = "$JS.ACK.>"
)

// NamesBucket is the JetStream bucket a document watcher keeps its collection id to name map in. Provisioning
// creates it; a watcher may only open it and read and write the keys of its own project.
const NamesBucket = "WATCHER_PG_NAMES"

// NamesSlot is the replication slot of the document watcher, which names its key in the names bucket; one per project.
const NamesSlot = "cdc_documentdb"

// OffsetsBucket is the bucket a MySQL watcher keeps its binlog resume offset in, under the keys <subject prefix>.<schema>.
const OffsetsBucket = "WATCHER_MYSQL_OFFSETS"

const (
	subjectOffsetsStreamInfo = "$JS.API.STREAM.INFO.KV_" + OffsetsBucket
	// offsetsKeyScope and offsetsDirectGetScope name one exact key: a watcher writes only <subject prefix>.<schema>
	// and that plus ".seeded", so a project can never fill the shared bucket with keys of its own invention.
	offsetsKeyScope       = "$KV." + OffsetsBucket + ".%s"
	offsetsDirectGetScope = "$JS.API.DIRECT.GET.KV_" + OffsetsBucket + ".$KV." + OffsetsBucket + ".%s"
	offsetsSeededSuffix   = ".seeded"
)

// offsetKeyChars is what the watcher leaves in a key (mysql.OffsetKey): any other character becomes "_", which is
// also why a schema can never put a wildcard into the key.
var offsetKeyChars = regexp.MustCompile(`[^A-Za-z0-9_.=/-]`)

// offsetKey is the key a MySQL watcher of the project saves its offset under, as the watcher spells it.
func offsetKey(projectID, schema string) (string, error) {
	key := offsetKeyChars.ReplaceAllString("cdc."+projectID+"."+schema, "_")
	for _, token := range strings.Split(key, ".") {
		if token == "" {
			return "", fmt.Errorf("schema %q cannot be part of a bus key", schema)
		}
	}
	return key, nil
}

const (
	// subjectNamesStreamInfo is how a client opens the bucket: the info of the stream behind it.
	subjectNamesStreamInfo = "$JS.API.STREAM.INFO.KV_" + NamesBucket
	// namesKeyScope is the subject the project's one key is written under: documentdb.<subject prefix>.<slot>.
	namesKeyScope = "$KV." + NamesBucket + ".documentdb.cdc.%s." + NamesSlot
	// namesDirectGetScope is the direct get of the same keys; the key is part of the subject, so it can be scoped.
	namesDirectGetScope = "$JS.API.DIRECT.GET.KV_" + NamesBucket + ".$KV." + NamesBucket + ".documentdb.cdc.%s." + NamesSlot
)

// inboxPrefixRoot keeps every principal's request/reply inbox in its own
// subject space. Without it each client would need `_INBOX.>`, which is a
// cross-tenant read channel: replies to other connections' requests land
// there too.
const inboxPrefixRoot = "_INBOX_"

// Permissions is the subject allow-list handed to the NATS server for one
// connection. Anything not listed is denied — there is no deny-list and no
// implicit grant.
type Permissions struct {
	Publish     []string
	Subscribe   []string
	InboxPrefix string
}

// safeToken accepts only what is safe to splice into a NATS subject: no
// dots (which would widen the token), no `*`/`>` wildcards, no whitespace.
var safeToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// TenantWatcherPrincipal is the principal name for a project's CDC watcher.
func TenantWatcherPrincipal(projectID string) string {
	return tenantWatcherPrefix + projectID
}

// ProjectIDForPrincipal reports the project a tenant-watcher principal is
// scoped to. Service principals return ok=false.
func ProjectIDForPrincipal(principal string) (string, bool) {
	projectID, found := strings.CutPrefix(principal, tenantWatcherPrefix)
	if !found || !safeToken.MatchString(projectID) {
		return "", false
	}
	return projectID, true
}

// PermissionsFor resolves a principal to its subject allow-list. It fails
// closed: an unknown service name, a malformed project id or an unsafe
// stream name yields an error and no permissions.
func PermissionsFor(principal, cdcStream string) (Permissions, error) {
	if !safeToken.MatchString(cdcStream) {
		return Permissions{}, fmt.Errorf("unsafe CDC stream name")
	}

	switch principal {
	case PrincipalGraphQL:
		// Read plane: consumes tenant CDC and policy invalidations across
		// every project it serves, and drives its own push consumers.
		return withInbox(principal, Permissions{
			Publish:   []string{subjectJSInfo, streamInfoSubject(cdcStream), subjectJSConsumerAll, subjectJSAckAll},
			Subscribe: []string{subjectCDCAll, subjectPoliciesAll},
		}), nil

	case PrincipalProvisioning:
		// Control plane: announces policy changes and provisions the
		// shared CDC stream. Reads no tenant traffic.
		return withInbox(principal, Permissions{
			Publish: []string{subjectPoliciesAll, subjectSigningKeysChanged, subjectWorkChanged, subjectJSInfo, subjectJSStreamAll},
			// The queue: a server tells the others that there is work (EXC-1479).
			Subscribe: []string{subjectWorkChanged},
		}), nil
	}

	projectID, ok := ProjectIDForPrincipal(principal)
	if !ok {
		return Permissions{}, fmt.Errorf("unknown NATS principal")
	}
	return TenantWatcherPermissions(projectID, cdcStream)
}

// TenantWatcherPermissions is a project watcher's allow-list. A MySQL watcher also names the schemas it follows: each
// gets exactly its two offset keys, and a watcher that names none gets no offset key at all.
func TenantWatcherPermissions(projectID, cdcStream string, mysqlSchemas ...string) (Permissions, error) {
	if !safeToken.MatchString(projectID) {
		return Permissions{}, fmt.Errorf("unknown NATS principal")
	}
	if !safeToken.MatchString(cdcStream) {
		return Permissions{}, fmt.Errorf("unsafe CDC stream name")
	}
	offsets, err := offsetGrants(projectID, mysqlSchemas)
	if err != nil {
		return Permissions{}, err
	}
	// Accepted: stream info of the CDC stream and of the two buckets answers any client with the subjects they hold
	// (subjects_filter), so a watcher can list other projects' ids and key names, never values. Opening a bucket needs it.
	// Tenant watcher: publish-only, and only beneath its own project
	// prefix, plus its own keys of the names and offsets buckets. Subscribing is limited to
	// its own JetStream ack inbox.
	return withInbox(tenantInboxToken(projectID), Permissions{
		Publish: append([]string{
			fmt.Sprintf("cdc.%s.>", projectID),
			subjectJSInfo,
			streamInfoSubject(cdcStream),
			subjectNamesStreamInfo,
			fmt.Sprintf(namesKeyScope, projectID),
			fmt.Sprintf(namesDirectGetScope, projectID),
		}, offsets...),
	}), nil
}

func offsetGrants(projectID string, schemas []string) ([]string, error) {
	if len(schemas) == 0 {
		return nil, nil
	}
	grants := []string{subjectOffsetsStreamInfo}
	for _, schema := range schemas {
		key, err := offsetKey(projectID, schema)
		if err != nil {
			return nil, err
		}
		for _, exact := range []string{key, key + offsetsSeededSuffix} {
			grants = append(grants, fmt.Sprintf(offsetsKeyScope, exact), fmt.Sprintf(offsetsDirectGetScope, exact))
		}
	}
	return grants, nil
}

// InboxPrefixFor reports the request/reply inbox prefix a principal must
// configure on its client. Blank for an unknown principal and for one the
// matrix grants no inbox — in both cases the client sets no prefix.
func InboxPrefixFor(principal string) string {
	perms, err := PermissionsFor(principal, "CDC")
	if err != nil {
		return ""
	}
	return perms.InboxPrefix
}

func streamInfoSubject(cdcStream string) string {
	return "$JS.API.STREAM.INFO." + cdcStream
}

func tenantInboxToken(projectID string) string {
	return "tw_" + projectID
}

func withInbox(token string, perms Permissions) Permissions {
	perms.InboxPrefix = inboxPrefixRoot + token
	perms.Subscribe = append(perms.Subscribe, perms.InboxPrefix+".>")
	return perms
}
