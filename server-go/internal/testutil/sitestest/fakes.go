// Package sitestest holds in-memory stand-ins for the Sites store, the CDN and
// the project CORS list, and builders for test archives.
package sitestest

import (
	"context"
	"errors"
	"io"
	"sort"

	"github.com/excalibase/provisioning-poc/internal/sites"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/cfworkers"
)

// MemoryStore is an in-memory Store with the Postgres store's refusals.
type MemoryStore struct {
	mu      sync.Mutex
	Sites   map[string]sites.Site
	Leases  map[string]Lease
	Deploys map[string]sites.Deploy
	// Tokens are the sites' deploy tokens by id; deleting a site deletes its tokens.
	Tokens map[string]sites.DeployToken
	// Attempts are each project's deploy attempts, for the hourly rate.
	Attempts map[string][]time.Time
	// Code is each server deploy's kept modules, by deploy id; CodeReads counts GetCode calls.
	Code map[string][]byte
	// Vars are the sites' runtime variables by site id.
	Vars map[string]map[string]string
	// ServerSecrets are each project's server-visible secret names.
	ServerSecrets map[string][]string
	CodeReads     int
	// prunedBudget is the byte budget of each site's last prune; published each site's last published deploy.
	prunedBudget map[string]int64
	published    map[string]string
	Now          func() time.Time
	// OnClaim runs as a lease is taken, before it is granted, for tests that change things meanwhile.
	OnClaim func()
}

// Lease is who holds a site and until when.
type Lease struct {
	Token string
	Until time.Time
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{Sites: map[string]sites.Site{}, Leases: map[string]Lease{}, Deploys: map[string]sites.Deploy{}, Tokens: map[string]sites.DeployToken{},
		Attempts: map[string][]time.Time{}, Code: map[string][]byte{}, prunedBudget: map[string]int64{}, published: map[string]string{}, Now: time.Now}
}

// ExpireLease ends a site's lease now, as a deploy outliving it would see.
func (m *MemoryStore) ExpireLease(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lease := m.Leases[id]
	lease.Until = m.Now().Add(-time.Second)
	m.Leases[id] = lease
}

// LeaseHolder is the token holding the site, "" when none.
func (m *MemoryStore) LeaseHolder(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Leases[id].Token
}

// holds reports whether lease is the site's current, unexpired lease; mu must be held.
func (m *MemoryStore) holds(id, lease string) bool {
	held, ok := m.Leases[id]
	return ok && held.Token == lease && held.Until.After(m.Now())
}

func (m *MemoryStore) Create(_ context.Context, site *sites.Site, maxSites, maxServerSites int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, heldServer := 0, 0
	for _, existing := range m.Sites {
		if existing.Name == site.Name {
			return sites.ErrSiteNameTaken
		}
		if existing.ProjectID == site.ProjectID {
			held++
			if existing.Kind == sites.KindServer {
				heldServer++
			}
		}
	}
	if held >= maxSites {
		return sites.ErrSiteLimitReached
	}
	if site.Kind == sites.KindServer && heldServer >= maxServerSites {
		return sites.ErrServerSiteLimitReached
	}
	m.Sites[site.ID] = *site
	return nil
}

func (m *MemoryStore) Get(_ context.Context, projectID, id string) (*sites.Site, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	site, ok := m.Sites[id]
	if !ok || site.ProjectID != projectID {
		return nil, nil
	}
	return &site, nil
}

func (m *MemoryStore) List(_ context.Context, projectID string) ([]*sites.Site, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*sites.Site{}
	for _, site := range m.Sites {
		if site.ProjectID == projectID {
			copied := site
			out = append(out, &copied)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemoryStore) ListSites(_ context.Context) ([]*sites.Site, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*sites.Site{}
	for _, site := range m.Sites {
		copied := site
		out = append(out, &copied)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemoryStore) ListServerSites(_ context.Context) ([]*sites.Site, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*sites.Site{}
	for _, site := range m.Sites {
		if site.Kind == sites.KindServer {
			copied := site
			out = append(out, &copied)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemoryStore) UpdateSettings(_ context.Context, projectID, id string, spaFallback bool) (*sites.Site, error) {
	return m.edit(projectID, id, func(site *sites.Site) { site.SPAFallback = spaFallback })
}

func (m *MemoryStore) RuntimeVars(_ context.Context, projectID, id string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if site, ok := m.Sites[id]; !ok || site.ProjectID != projectID {
		return nil, sites.ErrSiteNotFound
	}
	copied := map[string]string{}
	for name, value := range m.Vars[id] {
		copied[name] = value
	}
	return copied, nil
}

func (m *MemoryStore) SetRuntimeVars(_ context.Context, projectID, id string, vars map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if site, ok := m.Sites[id]; !ok || site.ProjectID != projectID {
		return sites.ErrSiteNotFound
	}
	if m.Vars == nil {
		m.Vars = map[string]map[string]string{}
	}
	copied := map[string]string{}
	for name, value := range vars {
		copied[name] = value
	}
	m.Vars[id] = copied
	return nil
}

func (m *MemoryStore) SetRuntimeVar(_ context.Context, projectID, id, name, value string, limit int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if site, ok := m.Sites[id]; !ok || site.ProjectID != projectID {
		return sites.ErrSiteNotFound
	}
	if _, held := m.Vars[id][name]; !held && len(m.Vars[id]) >= limit {
		return sites.ErrRuntimeVarLimit
	}
	if m.Vars == nil {
		m.Vars = map[string]map[string]string{}
	}
	if m.Vars[id] == nil {
		m.Vars[id] = map[string]string{}
	}
	m.Vars[id][name] = value
	return nil
}

func (m *MemoryStore) DeleteRuntimeVar(_ context.Context, projectID, id, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if site, ok := m.Sites[id]; !ok || site.ProjectID != projectID {
		return sites.ErrSiteNotFound
	}
	delete(m.Vars[id], name)
	return nil
}

func (m *MemoryStore) ServerVisibleSecrets(_ context.Context, projectID string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.ServerSecrets[projectID]...), nil
}

func (m *MemoryStore) SetServerVisibleSecrets(_ context.Context, projectID string, names []string, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ServerSecrets == nil {
		m.ServerSecrets = map[string][]string{}
	}
	sorted := append([]string{}, names...)
	sort.Strings(sorted)
	m.ServerSecrets[projectID] = sorted
	return nil
}

func (m *MemoryStore) edit(projectID, id string, change func(*sites.Site)) (*sites.Site, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	site, ok := m.Sites[id]
	if !ok || site.ProjectID != projectID {
		return nil, sites.ErrSiteNotFound
	}
	change(&site)
	m.Sites[id] = site
	return &site, nil
}

func (m *MemoryStore) Delete(_ context.Context, projectID, id, lease string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	site, ok := m.Sites[id]
	if !ok || site.ProjectID != projectID {
		return sites.ErrSiteNotFound
	}
	if !m.holds(id, lease) {
		return sites.ErrLeaseLost
	}
	delete(m.Sites, id)
	delete(m.Vars, id)
	for deployID, deploy := range m.Deploys {
		if deploy.SiteID == id {
			delete(m.Deploys, deployID)
			delete(m.Code, deployID)
		}
	}
	for tokenID, token := range m.Tokens {
		if token.SiteID == id {
			delete(m.Tokens, tokenID)
		}
	}
	return nil
}

func (m *MemoryStore) ClaimDeploy(_ context.Context, projectID, id, lease string, until time.Time) error {
	if m.OnClaim != nil {
		m.OnClaim()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	site, ok := m.Sites[id]
	if !ok || site.ProjectID != projectID {
		return sites.ErrSiteNotFound
	}
	if held, ok := m.Leases[id]; ok && held.Until.After(m.Now()) {
		return sites.ErrSiteBusy
	}
	m.Leases[id] = Lease{Token: lease, Until: until}
	return nil
}

func (m *MemoryStore) ReleaseDeploy(_ context.Context, _, id, lease string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Leases[id].Token == lease {
		delete(m.Leases, id)
	}
	return nil
}

func (m *MemoryStore) MarkCorsClaimed(_ context.Context, projectID, id string) error {
	_, err := m.edit(projectID, id, func(site *sites.Site) { site.CorsClaimed = true })
	return err
}

func (m *MemoryStore) CreateDeploy(_ context.Context, deploy *sites.Deploy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Deploys[deploy.ID] = *deploy
	return nil
}

// FinishDeploy honours a cancelled context as the database driver would.
func (m *MemoryStore) FinishDeploy(ctx context.Context, deploy *sites.Deploy, lease string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	if deploy.Status == sites.DeploySucceeded && !m.holds(deploy.SiteID, lease) {
		m.mu.Unlock()
		return sites.ErrLeaseLost
	}
	m.Deploys[deploy.ID] = *deploy
	m.mu.Unlock()
	if deploy.Status != sites.DeploySucceeded {
		return nil
	}
	_, err := m.edit(deploy.ProjectID, deploy.SiteID, func(site *sites.Site) { site.LiveDeployID = deploy.ID })
	return err
}

func (m *MemoryStore) SetLive(ctx context.Context, projectID, siteID, deployID, lease string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	held := m.holds(siteID, lease)
	m.mu.Unlock()
	if !held {
		return sites.ErrLeaseLost
	}
	_, err := m.edit(projectID, siteID, func(site *sites.Site) { site.LiveDeployID = deployID })
	return err
}

func (m *MemoryStore) GetDeploy(_ context.Context, projectID, siteID, id string) (*sites.Deploy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	deploy, ok := m.Deploys[id]
	if !ok || deploy.ProjectID != projectID || deploy.SiteID != siteID {
		return nil, nil
	}
	return &deploy, nil
}

func (m *MemoryStore) ListDeploys(_ context.Context, projectID, siteID string, limit int) ([]*sites.Deploy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*sites.Deploy{}
	for _, deploy := range m.Deploys {
		if deploy.ProjectID == projectID && deploy.SiteID == siteID {
			copied := deploy
			out = append(out, &copied)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) PutCode(_ context.Context, deploy *sites.Deploy, packed []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.Deploys[deploy.ID]; !ok {
		return sites.ErrDeployNotFound
	}
	m.Code[deploy.ID] = append([]byte(nil), packed...)
	return nil
}

func (m *MemoryStore) GetCode(_ context.Context, projectID, siteID, deployID string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.CodeReads++
	deploy, ok := m.Deploys[deployID]
	packed, kept := m.Code[deployID]
	if !ok || !kept || deploy.ProjectID != projectID || deploy.SiteID != siteID {
		return nil, sites.ErrServerCodeGone
	}
	return packed, nil
}

// PrunedWithBudget reports whether the site's last prune was held to budget bytes.
func (m *MemoryStore) PrunedWithBudget(siteID string, budget int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prunedBudget[siteID] == budget
}

func (m *MemoryStore) MarkPublished(_ context.Context, deploy *sites.Deploy, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.published[deploy.SiteID] = deploy.ID
	return nil
}

// Published is the site's deploy Cloudflare last ran.
func (m *MemoryStore) Published(siteID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.published[siteID]
}

// PruneCode keeps what the Postgres store keeps.
func (m *MemoryStore) PruneCode(_ context.Context, projectID, siteID string, retention sites.CodeRetention) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prunedBudget[siteID] = retention.MaxBytes
	succeeded := []sites.Deploy{}
	for deployID, deploy := range m.Deploys {
		if _, held := m.Code[deployID]; held && deploy.ProjectID == projectID && deploy.SiteID == siteID && deploy.Status == sites.DeploySucceeded {
			succeeded = append(succeeded, deploy)
		}
	}
	sort.Slice(succeeded, func(i, j int) bool { return succeeded[i].CreatedAt.After(succeeded[j].CreatedAt) })
	kept := map[string]bool{m.Sites[siteID].LiveDeployID: true, m.published[siteID]: true}
	var running int64
	for i, deploy := range succeeded {
		running += int64(len(m.Code[deploy.ID]))
		if i < retention.Keep && running <= retention.MaxBytes {
			kept[deploy.ID] = true
		}
	}
	for deployID := range m.Code {
		deploy := m.Deploys[deployID]
		recent := deploy.Status == sites.DeployPending && deploy.CreatedAt.After(retention.PendingSince)
		if deploy.SiteID == siteID && !recent && !kept[deployID] {
			delete(m.Code, deployID)
		}
	}
	return nil
}

func (m *MemoryStore) ReturnDeploySlot(_ context.Context, projectID string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	attempts := m.Attempts[projectID]
	for i, attempt := range attempts {
		if attempt.Equal(at) {
			m.Attempts[projectID] = append(append([]time.Time{}, attempts[:i]...), attempts[i+1:]...)
			return nil
		}
	}
	return nil
}

func (m *MemoryStore) TakeDeploySlot(_ context.Context, projectID string, now time.Time, window time.Duration, maxSlots int) (time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := []time.Time{}
	for _, at := range m.Attempts[projectID] {
		if at.After(now.Add(-window)) {
			kept = append(kept, at)
		}
	}
	m.Attempts[projectID] = kept
	if len(kept) >= maxSlots {
		sort.Slice(kept, func(i, j int) bool { return kept[i].After(kept[j]) })
		return kept[maxSlots-1].Add(window).Sub(now), nil
	}
	m.Attempts[projectID] = append(kept, now)
	return 0, nil
}

func (m *MemoryStore) CreateDeployToken(_ context.Context, token *sites.DeployToken, maxPerSite int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	site, ok := m.Sites[token.SiteID]
	if !ok || site.ProjectID != token.ProjectID {
		return sites.ErrSiteNotFound
	}
	held := 0
	for _, existing := range m.Tokens {
		if existing.SiteID == token.SiteID {
			held++
		}
	}
	if held >= maxPerSite {
		return sites.ErrDeployTokenLimitReached
	}
	m.Tokens[token.ID] = *token
	return nil
}

func (m *MemoryStore) ListDeployTokens(_ context.Context, projectID, siteID string) ([]*sites.DeployToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*sites.DeployToken{}
	for _, token := range m.Tokens {
		if token.ProjectID == projectID && token.SiteID == siteID {
			copied := token
			out = append(out, &copied)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) DeleteDeployToken(_ context.Context, projectID, siteID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, ok := m.Tokens[id]
	if !ok || token.ProjectID != projectID || token.SiteID != siteID {
		return sites.ErrDeployTokenNotFound
	}
	delete(m.Tokens, id)
	return nil
}

func (m *MemoryStore) FindDeployToken(_ context.Context, hash string) (*sites.DeployToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, token := range m.Tokens {
		if token.Hash == hash {
			copied := token
			return &copied, nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) TouchDeployToken(_ context.Context, id string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if token, ok := m.Tokens[id]; ok {
		token.LastUsedAt = &at
		m.Tokens[id] = token
	}
	return nil
}

// Outbound stands in for the router's dispatch binding: it names Worker, or fails with Fail.
type Outbound struct {
	mu     sync.Mutex
	Worker string
	Fail   error
	Reads  int
}

func (o *Outbound) DispatchOutbound(_ context.Context, _ string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.Reads++
	return o.Worker, o.Fail
}

// Publisher stands in for Cloudflare; it asks for every hash it has not stored yet.
type Publisher struct {
	mu        sync.Mutex
	Stored    map[string]string
	Published map[string]cfworkers.AssetConfig
	// Versions is each script's last published version; ModuleBodies its modules as sent.
	Versions     map[string]cfworkers.ScriptVersion
	ModuleBodies map[string]map[string]string
	Deleted      []string
	Sessions     int
	FailSession  error
	FailPut      error
	Forget       bool
	// BeforePut runs at the start of PutScript, with the context it was called with.
	BeforePut func(ctx context.Context)
	// Hosts is the hostname → script table; FailKV fails every write to it.
	Hosts  map[string]string
	FailKV error
	// FailHost fails the writes of that hostname only.
	FailHost string
	// Calls records publish, delete and host writes in order.
	Calls []string
}

func NewPublisher() *Publisher {
	return &Publisher{Stored: map[string]string{}, Published: map[string]cfworkers.AssetConfig{}, Hosts: map[string]string{},
		Versions: map[string]cfworkers.ScriptVersion{}, ModuleBodies: map[string]map[string]string{}}
}

func (f *Publisher) kvFailure(key string) error {
	if f.FailKV == nil && f.FailHost != "" && f.FailHost == key {
		return errors.New("this hostname cannot be written")
	}
	return f.FailKV
}

func (f *Publisher) PutKV(_ context.Context, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.kvFailure(key); err != nil {
		return err
	}
	f.Calls = append(f.Calls, "put-host")
	f.Hosts[key] = value
	return nil
}

func (f *Publisher) DeleteKV(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.kvFailure(key); err != nil {
		return err
	}
	f.Calls = append(f.Calls, "delete-host")
	delete(f.Hosts, key)
	return nil
}

func (f *Publisher) StartUploadSession(_ context.Context, _ string, manifest map[string]cfworkers.ManifestEntry) (cfworkers.UploadSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Sessions++
	if f.FailSession != nil {
		return cfworkers.UploadSession{}, f.FailSession
	}
	if f.Forget {
		f.Stored = map[string]string{}
	}
	var missing []string
	for _, entry := range manifest {
		if _, ok := f.Stored[entry.Hash]; !ok {
			missing = append(missing, entry.Hash)
		}
	}
	if len(missing) == 0 {
		return cfworkers.UploadSession{JWT: "completion-from-session"}, nil
	}
	sort.Strings(missing)
	buckets := [][]string{}
	for _, hash := range missing {
		buckets = append(buckets, []string{hash})
	}
	return cfworkers.UploadSession{JWT: "upload-jwt", Buckets: buckets}, nil
}

func (f *Publisher) UploadBucket(_ context.Context, uploadJWT string, assets []cfworkers.Asset) (string, error) {
	if uploadJWT != "upload-jwt" {
		return "", errors.New("wrong upload token")
	}
	for _, asset := range assets {
		reader, err := asset.Open()
		if err != nil {
			return "", err
		}
		body := make([]byte, 1<<16)
		read, _ := reader.Read(body)
		_ = reader.Close()
		f.mu.Lock()
		f.Stored[asset.Hash] = string(body[:read])
		f.mu.Unlock()
	}
	return "completion-from-upload", nil
}

func (f *Publisher) PutScript(ctx context.Context, script string, version cfworkers.ScriptVersion) error {
	if f.BeforePut != nil {
		f.BeforePut(ctx)
	}
	if f.FailPut != nil {
		return f.FailPut
	}
	if version.AssetsJWT != "completion-from-upload" && version.AssetsJWT != "completion-from-session" {
		return errors.New("published without a completion token")
	}
	bodies := map[string]string{}
	for _, mod := range version.Modules {
		reader, err := mod.Open()
		if err != nil {
			return err
		}
		body, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			return err
		}
		bodies[mod.Name] = string(body)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "put-script")
	f.Published[script] = version.Assets
	f.Versions[script] = version
	f.ModuleBodies[script] = bodies
	return nil
}

func (f *Publisher) DeleteScript(_ context.Context, script string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "delete-script")
	f.Deleted = append(f.Deleted, script)
	delete(f.Published, script)
	return nil
}

// Origins is the project CORS list with per-owner claims.
type Origins struct {
	mu      sync.Mutex
	Origins []string
	Owners  map[string][]string
	FailAdd error
}

func NewOrigins(existing ...string) *Origins {
	return &Origins{Origins: existing, Owners: map[string][]string{}}
}

func (f *Origins) AddCorsOrigin(_ context.Context, _, origin, owner string) (bool, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailAdd != nil {
		return false, nil, f.FailAdd
	}
	for _, existing := range f.Origins {
		if existing == origin {
			return false, f.Origins, nil
		}
	}
	f.Origins = append(f.Origins, origin)
	f.Owners[owner] = append(f.Owners[owner], origin)
	return true, f.Origins, nil
}

func (f *Origins) ReleaseAppCorsOrigins(_ context.Context, _, owner string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	released := f.Owners[owner]
	delete(f.Owners, owner)
	kept := []string{}
	for _, origin := range f.Origins {
		owned := false
		for _, mine := range released {
			owned = owned || mine == origin
		}
		if !owned {
			kept = append(kept, origin)
		}
	}
	f.Origins = kept
	return released, nil
}

// Secrets is a stand-in for the project's secret store; Err fails every read.
type Secrets struct {
	mu     sync.Mutex
	Values map[string]string
	Err    error
	Reads  int
}

func NewSecrets(values map[string]string) *Secrets { return &Secrets{Values: values} }

func (s *Secrets) Secrets(_ context.Context, _ string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Reads++
	if s.Err != nil {
		return nil, s.Err
	}
	copied := map[string]string{}
	for name, value := range s.Values {
		copied[name] = value
	}
	return copied, nil
}
