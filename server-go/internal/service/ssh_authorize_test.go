package service

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"reflect"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	sshOpenProject = "proj-a3k9fx7b2k"
	sshOpenSuffix  = "db.example.test"
	sshOpenKey     = "sshk_1"
	sshOpenUser    = "user-1"
	sshOpenOrg     = "org-1"
	sshOpenClient  = "203.0.113.9"
)

var sshOpenNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// sshWorld is live state the authorizer reads: every call returns what is
// there at that moment, so a test can change it between two calls.
type sshWorld struct {
	key       *SSHKeyState
	user      *SSHUserState
	instance  *domain.DatabaseInstance
	role      string
	suspended bool
	tunnel    domain.SSHTunnelSwitch
	allow     domain.DBSourceAllowList
	banned    bool
	fail      map[string]error
	calls     []string
	roleAsked [2]string
	// looseStore answers any id with the one key, user and instance it has.
	looseStore bool
}

func (w *sshWorld) step(name string) error {
	w.calls = append(w.calls, name)
	return w.fail[name]
}

func (w *sshWorld) SSHKey(_ context.Context, keyID string) (*SSHKeyState, error) {
	if err := w.step("key"); err != nil || w.key == nil || (w.key.ID != keyID && !w.looseStore) {
		return nil, err
	}
	return w.key, nil
}

func (w *sshWorld) TunnelUser(_ context.Context, userID string) (*SSHUserState, error) {
	if err := w.step("user"); err != nil || w.user == nil || (w.user.ID != userID && !w.looseStore) {
		return nil, err
	}
	return w.user, nil
}

func (w *sshWorld) Database(_ context.Context, projectID string) (*domain.DatabaseInstance, error) {
	if err := w.step("database"); err != nil || w.instance == nil || (w.instance.ProjectID != projectID && !w.looseStore) {
		return nil, err
	}
	return w.instance, nil
}

func (w *sshWorld) MemberRole(_ context.Context, userID string, inst *domain.DatabaseInstance) (string, error) {
	w.roleAsked = [2]string{userID, inst.OrgID}
	return w.role, w.step("role")
}

func (w *sshWorld) OrgSuspended(context.Context, string) (bool, error) {
	return w.suspended, w.step("org")
}

func (w *sshWorld) TunnelSwitch(context.Context, string) (domain.SSHTunnelSwitch, error) {
	return w.tunnel, w.step("switch")
}

func (w *sshWorld) AllowList(context.Context, string) (domain.DBSourceAllowList, error) {
	return w.allow, w.step("allow-list")
}

func (w *sshWorld) Banned(context.Context, string, string) (bool, error) {
	return w.banned, w.step("bans")
}

func newSSHWorld() *sshWorld {
	return &sshWorld{
		key:  &SSHKeyState{ID: sshOpenKey, UserID: sshOpenUser, Fingerprint: "SHA256:abc"},
		user: &SSHUserState{ID: sshOpenUser, Active: true, EmailVerified: true},
		instance: &domain.DatabaseInstance{ProjectID: sshOpenProject, OrgID: sshOpenOrg, DBType: domain.PostgreSQL, Status: "ACTIVE",
			Namespace: "ns-" + sshOpenProject, Infra: domain.NewInfraNames(sshOpenProject)},
		role:   domain.OrgRoleDeveloper,
		tunnel: domain.SSHTunnelSwitch{Enabled: true},
		fail:   map[string]error{},
	}
}

func (w *sshWorld) authorize(req SSHAuthorizeRequest) domain.SSHDecision {
	return w.authorizer().Authorize(context.Background(), req)
}

func (w *sshWorld) authorizer() *SSHAuthorizer {
	authorizer, err := NewSSHAuthorizer(w, w, sshOpenSuffix)
	if err != nil {
		panic(err)
	}
	authorizer.now = func() time.Time { return sshOpenNow }
	return authorizer.WithPolicy(roleMirrorPolicy{w})
}

// roleMirrorPolicy answers as the managed policies the roles mirror do: a developer, an admin and an owner may
// open a tunnel, a viewer and a stranger may not. The world's role stands for the person's attachments.
type roleMirrorPolicy struct{ world *sshWorld }

func (p roleMirrorPolicy) ProjectAllows(ctx context.Context, userID, _ string, _ authz.Action) (bool, error) {
	role, err := p.world.MemberRole(ctx, userID, p.world.instance)
	if err != nil {
		return false, err
	}
	return role == domain.OrgRoleDeveloper || role == domain.OrgRoleAdmin || role == domain.OrgRoleOwner, nil
}

func sshOpenRequest() SSHAuthorizeRequest {
	return SSHAuthorizeRequest{KeyID: sshOpenKey, Host: sshOpenProject + "." + sshOpenSuffix, Port: 5432, ClientIP: sshOpenClient}
}

func TestSSHAuthorize_AllowsAMemberAndReturnsOnlyStoredAddresses(t *testing.T) {
	w := newSSHWorld()
	got := w.authorize(sshOpenRequest())
	want := domain.SSHDecision{Allow: true, ProjectID: sshOpenProject, Engine: domain.SSHEnginePostgres,
		InternalHost: sshOpenProject + "-postgres-rw.ns-" + sshOpenProject + ".svc.cluster.local", InternalPort: 5432,
		KeyID: sshOpenKey, UserID: sshOpenUser, Fingerprint: "SHA256:abc"}
	if got != want {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if w.roleAsked != [2]string{sshOpenUser, sshOpenOrg} {
		t.Fatalf("membership was read for %v, not for the key's user in the project's org", w.roleAsked)
	}
}

type sshDenyCase struct {
	change func(w *sshWorld, req *SSHAuthorizeRequest)
	reason domain.SSHDenyReason
}

func timeAt(offset time.Duration) *time.Time {
	at := sshOpenNow.Add(offset)
	return &at
}

var sshDenyCases = map[string]sshDenyCase{
	"unknown key":                    {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.key = nil }, domain.SSHDenyForbidden},
	"another key id":                 {func(_ *sshWorld, r *SSHAuthorizeRequest) { r.KeyID = "sshk_ffffffffffffffffffffffffffffffff" }, domain.SSHDenyForbidden},
	"empty key id":                   {func(_ *sshWorld, r *SSHAuthorizeRequest) { r.KeyID = "" }, domain.SSHDenyForbidden},
	"revoked key":                    {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.key.RevokedAt = timeAt(-time.Minute) }, domain.SSHDenyForbidden},
	"expired key":                    {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.key.ExpiresAt = timeAt(-time.Second) }, domain.SSHDenyForbidden},
	"key expiring this instant":      {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.key.ExpiresAt = timeAt(0) }, domain.SSHDenyForbidden},
	"key with no user":               {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.key.UserID = "" }, domain.SSHDenyForbidden},
	"deleted user":                   {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.user = nil }, domain.SSHDenyForbidden},
	"deactivated user":               {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.user.Active = false }, domain.SSHDenyForbidden},
	"suspended user":                 {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.user.Suspended = true }, domain.SSHDenyForbidden},
	"unverified email":               {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.user.EmailVerified = false }, domain.SSHDenyForbidden},
	"service principal":              {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.user.Service = true }, domain.SSHDenyForbidden},
	"an ip literal as host":          {func(_ *sshWorld, r *SSHAuthorizeRequest) { r.Host = "10.0.0.5" }, domain.SSHDenyNoSuchTarget},
	"an internal service as host":    {func(_ *sshWorld, r *SSHAuthorizeRequest) { r.Host = "platform-db-rw.excalibase.svc.cluster.local" }, domain.SSHDenyNoSuchTarget},
	"the public port":                {func(_ *sshWorld, r *SSHAuthorizeRequest) { r.Port = 30432 }, domain.SSHDenyNoSuchTarget},
	"a project that does not exist":  {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.instance = nil }, domain.SSHDenyNoSuchTarget},
	"not a member":                   {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.role = "" }, domain.SSHDenyForbidden},
	"viewer":                         {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.role = domain.OrgRoleViewer }, domain.SSHDenyForbidden},
	"an unknown role":                {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.role = "platform_admin" }, domain.SSHDenyForbidden},
	"suspended org":                  {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.suspended = true }, domain.SSHDenyForbidden},
	"mysql port on postgres":         {func(_ *sshWorld, r *SSHAuthorizeRequest) { r.Port = 3306 }, domain.SSHDenyNoSuchTarget},
	"a project with no database":     {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.instance.NoDatabase = true }, domain.SSHDenyNoSuchTarget},
	"a project with no stored names": {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.instance.Infra = domain.InfraNames{} }, domain.SSHDenyNoSuchTarget},
	"switch off":                     {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.tunnel.Enabled = false }, domain.SSHDenySwitchOff},
	"paused project":                 {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.instance.Status = "PAUSED" }, domain.SSHDenyProjectNotRunning},
	"project being deleted":          {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.instance.Status = "DELETING" }, domain.SSHDenyProjectNotRunning},
	"project still provisioning":     {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.instance.Status = "PROVISIONING" }, domain.SSHDenyProjectNotRunning},
	"project with no status":         {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.instance.Status = "" }, domain.SSHDenyProjectNotRunning},
	"outside the allow-list": {func(w *sshWorld, _ *SSHAuthorizeRequest) {
		w.allow = domain.DBSourceAllowList{Access: domain.DBSourceAccessListed, Sources: []string{"198.51.100.0/24"}}
	}, domain.SSHDenyForbidden},
	"allow-list with no client address": {func(w *sshWorld, r *SSHAuthorizeRequest) {
		w.allow = domain.DBSourceAllowList{Access: domain.DBSourceAccessListed, Sources: []string{"203.0.113.0/24"}}
		r.ClientIP = ""
	}, domain.SSHDenyForbidden},
	"a host-only database": {func(w *sshWorld, _ *SSHAuthorizeRequest) {
		w.allow = domain.DBSourceAllowList{Access: domain.DBSourceAccessHost}
	}, domain.SSHDenyForbidden},
	"banned address": {func(w *sshWorld, _ *SSHAuthorizeRequest) { w.banned = true }, domain.SSHDenyBanned},
}

func TestSSHAuthorize_DecisionTable(t *testing.T) {
	for name, tc := range sshDenyCases {
		t.Run(name, func(t *testing.T) {
			w := newSSHWorld()
			req := sshOpenRequest()
			tc.change(w, &req)
			got := w.authorize(req)
			if got.Allow || got.Reason != tc.reason {
				t.Fatalf("got %+v, want a refusal with %q", got, tc.reason)
			}
			if got.InternalHost != "" || got.InternalPort != 0 || got.Engine != "" {
				t.Fatalf("a refusal carried an address: %+v", got)
			}
		})
	}
}

func TestSSHAuthorize_AllowedVariants(t *testing.T) {
	cases := map[string]func(w *sshWorld, req *SSHAuthorizeRequest){
		"admin":              func(w *sshWorld, _ *SSHAuthorizeRequest) { w.role = domain.OrgRoleAdmin },
		"owner":              func(w *sshWorld, _ *SSHAuthorizeRequest) { w.role = domain.OrgRoleOwner },
		"the bare id":        func(_ *sshWorld, r *SSHAuthorizeRequest) { r.Host = sshOpenProject },
		"key expiring later": func(w *sshWorld, _ *SSHAuthorizeRequest) { w.key.ExpiresAt = timeAt(time.Second) },
		"allow-list set to any": func(w *sshWorld, _ *SSHAuthorizeRequest) {
			w.allow = domain.DBSourceAllowList{Access: domain.DBSourceAccessAny}
		},
		"inside the allow-list": func(w *sshWorld, _ *SSHAuthorizeRequest) {
			w.allow = domain.DBSourceAllowList{Access: domain.DBSourceAccessListed, Sources: []string{"203.0.113.0/24"}}
		},
		"outside, with ignore ticked": func(w *sshWorld, _ *SSHAuthorizeRequest) {
			w.allow = domain.DBSourceAllowList{Access: domain.DBSourceAccessListed, Sources: []string{"198.51.100.0/24"}}
			w.tunnel.IgnoresAllowList = true
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			w := newSSHWorld()
			req := sshOpenRequest()
			change(w, &req)
			if got := w.authorize(req); !got.Allow || got.Reason != "" || got.ProjectID != sshOpenProject {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// "Ignore the allow-list" does not ignore a ban.
func TestSSHAuthorize_IgnoringTheAllowListStillHonoursBans(t *testing.T) {
	w := newSSHWorld()
	w.tunnel.IgnoresAllowList, w.banned = true, true
	if got := w.authorize(sshOpenRequest()); got.Allow || got.Reason != domain.SSHDenyBanned {
		t.Fatalf("got %+v", got)
	}
}

// Whatever cannot be read refuses the open: there is no stale or default allow.
func TestSSHAuthorize_FailsClosedOnEveryRead(t *testing.T) {
	for _, step := range []string{"key", "user", "database", "role", "org", "switch", "allow-list", "bans"} {
		w := newSSHWorld()
		w.fail[step] = errors.New("db down")
		got := w.authorize(sshOpenRequest())
		if got.Allow || got.Reason != domain.SSHDenyUnavailable || got.InternalHost != "" {
			t.Errorf("%s unreadable: %+v", step, got)
		}
	}
}

// Nothing about a project is read for someone who is not a member of it: the
// switch, the allow-list and the bans are asked only after membership holds.
func TestSSHAuthorize_ANonMemberReadsNothingAboutTheProject(t *testing.T) {
	w := newSSHWorld()
	w.role = ""
	w.authorize(sshOpenRequest())
	for _, call := range w.calls {
		if call == "switch" || call == "allow-list" || call == "bans" || call == "org" {
			t.Fatalf("%q was read for a non-member: %v", call, w.calls)
		}
	}
	w = newSSHWorld()
	w.key = nil
	w.authorize(sshOpenRequest())
	if len(w.calls) != 1 {
		t.Fatalf("reads after an unknown key: %v", w.calls)
	}
}

// Every open is decided from state as it is at that call: nothing is cached.
func TestSSHAuthorize_ReadsLiveStateOnEveryCall(t *testing.T) {
	w := newSSHWorld()
	authorizer := w.authorizer()
	if got := authorizer.Authorize(context.Background(), sshOpenRequest()); !got.Allow {
		t.Fatalf("first open: %+v", got)
	}
	w.role = domain.OrgRoleViewer
	if got := authorizer.Authorize(context.Background(), sshOpenRequest()); got.Allow {
		t.Fatal("the role dropped between two opens and the second was still allowed")
	}
	w.role = domain.OrgRoleDeveloper
	w.key.RevokedAt = timeAt(0)
	if got := authorizer.Authorize(context.Background(), sshOpenRequest()); got.Allow {
		t.Fatal("the key was revoked between two opens and the next was still allowed")
	}
}

// The request names a key, a target and the client address, and nothing else:
// there is no field through which a caller's own identity or rights could
// stand in for the key's user (a platform admin gets no implicit access).
func TestSSHAuthorizeRequest_CarriesNoCallerIdentity(t *testing.T) {
	fields := []string{}
	requestType := reflect.TypeOf(SSHAuthorizeRequest{})
	for i := 0; i < requestType.NumField(); i++ {
		fields = append(fields, requestType.Field(i).Name)
	}
	if !reflect.DeepEqual(fields, []string{"KeyID", "Host", "Port", "ClientIP"}) {
		t.Fatalf("fields = %v", fields)
	}
	userFields := []string{}
	userType := reflect.TypeOf(SSHUserState{})
	for i := 0; i < userType.NumField(); i++ {
		userFields = append(userFields, userType.Field(i).Name)
	}
	if !reflect.DeepEqual(userFields, []string{"ID", "Active", "EmailVerified", "Suspended", "Service"}) {
		t.Fatalf("the user state gained a field (a platform role must never be one): %v", userFields)
	}
}

func TestNoProjectBans_BansNobody(t *testing.T) {
	banned, err := NoProjectBans{}.Banned(context.Background(), sshOpenProject, sshOpenClient)
	if banned || err != nil {
		t.Fatalf("got %v, %v", banned, err)
	}
}

func FuzzSSHAuthorize_NeverReturnsAnAddressFromTheClient(f *testing.F) {
	f.Add(sshOpenProject, 5432, sshOpenClient)
	f.Add("10.0.0.5", 5432, "")
	f.Add(sshOpenProject+"."+sshOpenSuffix+".evil.com", 3306, "::1")
	f.Fuzz(func(t *testing.T, host string, port int, clientIP string) {
		w := newSSHWorld()
		got := w.authorize(SSHAuthorizeRequest{KeyID: sshOpenKey, Host: host, Port: port, ClientIP: clientIP})
		if !got.Allow {
			if got.Reason == "" || got.InternalHost != "" {
				t.Fatalf("refusal %+v", got)
			}
			return
		}
		if got.InternalHost != sshOpenProject+"-postgres-rw.ns-"+sshOpenProject+".svc.cluster.local" || got.InternalPort != 5432 {
			t.Fatalf("%q:%d was allowed to %s:%d", host, port, got.InternalHost, got.InternalPort)
		}
	})
}

// A store that answers with a row for another id is not believed.
func TestSSHAuthorize_RefusesARowThatIsNotTheProjectAsked(t *testing.T) {
	w := newSSHWorld()
	w.looseStore = true
	req := sshOpenRequest()
	req.Host = "proj-zzzzzzzzz9"
	if got := w.authorize(req); got.Allow || got.Reason != domain.SSHDenyNoSuchTarget {
		t.Fatalf("got %+v", got)
	}
}

// What a store hands back is checked against what was asked: a key or a user
// with another id, or with no id at all, authenticates nobody.
func TestSSHAuthorize_RefusesKeysAndUsersThatAreNotTheOnesAsked(t *testing.T) {
	cases := map[string]func(w *sshWorld, req *SSHAuthorizeRequest){
		"an empty key id, and a stored key with none": func(w *sshWorld, r *SSHAuthorizeRequest) { w.key.ID, r.KeyID = "", "" },
		"a store that answers with another key":       func(w *sshWorld, r *SSHAuthorizeRequest) { w.looseStore, r.KeyID = true, "sshk_2" },
		"a store that answers with another user":      func(w *sshWorld, _ *SSHAuthorizeRequest) { w.looseStore, w.user.ID = true, "user-2" },
		"a key and a user that both have no id":       func(w *sshWorld, _ *SSHAuthorizeRequest) { w.key.UserID, w.user.ID = "", "" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			w := newSSHWorld()
			req := sshOpenRequest()
			change(w, &req)
			if got := w.authorize(req); got.Allow || got.Reason != domain.SSHDenyForbidden {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// An open with no parseable client address is refused before anything is read.
func TestSSHAuthorize_RefusesAnUnparseableClientAddressBeforeAnyRead(t *testing.T) {
	for _, clientIP := range []string{"", "not-an-ip", "203.0.113.9:22", "203.0.113.0/24", " 203.0.113.9"} {
		w := newSSHWorld()
		req := sshOpenRequest()
		req.ClientIP = clientIP
		got := w.authorize(req)
		if got.Allow || got.Reason != domain.SSHDenyForbidden || len(w.calls) != 0 {
			t.Errorf("%q: got %+v after reads %v", clientIP, got, w.calls)
		}
	}
}

func TestNewSSHAuthorizer_RefusesMissingParts(t *testing.T) {
	w := newSSHWorld()
	if _, err := NewSSHAuthorizer(nil, w, sshOpenSuffix); err == nil {
		t.Error("built with no facts")
	}
	if _, err := NewSSHAuthorizer(w, nil, sshOpenSuffix); err == nil {
		t.Error("built with no bans")
	}
	if authorizer, err := NewSSHAuthorizer(w, NoProjectBans{}, sshOpenSuffix); err != nil || authorizer == nil {
		t.Errorf("got %v, %v", authorizer, err)
	}
}
