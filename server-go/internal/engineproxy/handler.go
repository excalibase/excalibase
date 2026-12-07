package engineproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// maxCreateBody bounds the JSON the proxy reads to check a create.
const maxCreateBody = 1 << 20

// infoPath is the engine endpoint that reports its security options and daemon settings.
const infoPath = "/info"

// maxConcurrentBodyChecks bounds the bodies read and decoded at once: a 1 MiB create allocates about 90 MiB,
// so a flood of large creates would otherwise outgrow the proxy's memory.
const maxConcurrentBodyChecks = 2

// defaultBodyCheckWait is how long a body waits for a free slot: longer than a check takes,
// shorter than a client gives up.
const defaultBodyCheckWait = 2 * time.Second

// defaultBodyReadTimeout is the whole time a client has to send a body the proxy checks: a create is
// a few KiB, so this is generous, and without it a client that trickles a body holds a slot indefinitely.
const defaultBodyReadTimeout = 10 * time.Second

// defaultInspectTimeout bounds one inspect, and inspectAttempts how many are made: an engine busy with
// disk work can stall an inspect for longer than one try, and a stall is not a refusal.
const (
	defaultInspectTimeout = 10 * time.Second
	inspectAttempts       = 3
)

// errSlowBody answers a body that did not arrive in time.
var errSlowBody = errors.New("the request body did not arrive in time")

// errBusy answers a body that would exceed maxConcurrentBodyChecks; the caller retries.
var errBusy = fmt.Errorf("%w: too many requests are being checked", ErrRefused)

var (
	versionPrefix = regexp.MustCompile(`^/v[0-9]+\.[0-9]+(/.*)$`)
	// A container or exec reference: an id or a name, never "." or "..".
	ref            = `([A-Za-z0-9][A-Za-z0-9_.-]*)`
	containerPath  = regexp.MustCompile(`^/containers/` + ref + `(/[a-z]+)?$`)
	execPath       = regexp.MustCompile(`^/exec/` + ref + `/(start|json)$`)
	errNotManaged  = errors.New("not a container provisioning manages")
	errNoSuchThing = errors.New("no such container")
)

// route is what the proxy does with one method on a container sub-path
// ("" is the container itself).
type route int

const (
	routeManaged route = iota
	routeExecCreate
	routeStats
	// routeRename takes a new name a create could take (EXC-668).
	routeRename
)

// containerRoutes are the calls provisioning makes on a container it created.
var containerRoutes = map[string]route{
	"DELETE ":       routeManaged,
	"GET /json":     routeManaged,
	"POST /start":   routeManaged,
	"POST /stop":    routeManaged,
	"PUT /archive":  routeManaged,
	"GET /archive":  routeManaged,
	"HEAD /archive": routeManaged,
	"POST /exec":    routeExecCreate,
	"GET /logs":     routeManaged,
	"POST /wait":    routeManaged,
	"GET /stats":    routeStats,
	"POST /rename":  routeRename,
}

// Handler is the proxy. Build it with NewHandler.
type Handler struct {
	policy    Policy
	target    *url.URL
	transport http.RoundTripper
	forward   *httputil.ReverseProxy
	dial      func(ctx context.Context) (net.Conn, error)
	restarts  *restartGuard
	// disks holds each app disk's host directory on Docker; nil on Podman (EXC-844).
	disks *DiskDirs
	// bodyChecks holds a slot for each body being read and checked.
	bodyChecks chan struct{}
	// bodyCheckWait is how long a request waits for a slot before it is answered 503.
	bodyCheckWait time.Duration
	// bodyReadTimeout is the whole time a client has to send a body the proxy checks.
	bodyReadTimeout time.Duration
	// inspectTimeout is how long one inspect of the engine may take before it is tried again.
	inspectTimeout time.Duration
	// gvisor is what the engine said its "runsc" runtime runs (gvisor_runtime.go).
	gvisor gvisorCheck
	// loadSlots holds one slot per image load running (image_load.go); loadTimeout is a load's whole time.
	loadSlots   chan struct{}
	loadTimeout time.Duration
}

// NewHandler proxies allowed calls to target through transport.
func NewHandler(policy Policy, target *url.URL, transport http.RoundTripper) *Handler {
	forward := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			out.SetURL(target)
			out.Out.URL.Path = out.In.URL.Path
			out.Out.URL.RawPath = out.In.URL.RawPath
			out.Out.Host = target.Host
		},
		Transport: transport,
		// Image pulls and exec output stream; flush as bytes arrive.
		FlushInterval: -1,
	}
	return &Handler{policy: policy, target: target, transport: transport, forward: forward,
		bodyChecks: make(chan struct{}, maxConcurrentBodyChecks), bodyCheckWait: defaultBodyCheckWait, bodyReadTimeout: defaultBodyReadTimeout,
		inspectTimeout: defaultInspectTimeout, loadSlots: make(chan struct{}, maxConcurrentLoads), loadTimeout: DefaultImageLoadTimeout}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(context.WithValue(r.Context(), responseControlKey{}, http.NewResponseController(w)))
	if h.servePlatformInspect(w, r) || h.serveImageLoad(w, r) {
		return
	}
	if err := h.authorize(r); err != nil {
		h.refuse(w, r, err)
		return
	}
	if h.dial != nil && isExecUpgrade(r) {
		h.splice(w, r)
		return
	}
	if h.disks != nil && h.serveDiskVolume(w, r) {
		return
	}
	h.forward.ServeHTTP(w, r)
}

func (h *Handler) authorize(r *http.Request) error {
	raw := r.URL.Path
	if path.Clean(raw) != raw || r.URL.RawPath != "" {
		return refuse("path %q is not canonical", r.URL.EscapedPath())
	}
	api := stripVersion(raw)
	if api == "/images/create" && r.Method == http.MethodPost {
		if err := h.policy.CheckNotBuiltImageName(r.URL.Query().Get(fromImageKey)); err != nil {
			return err
		}
		return authorizeImagePull(r)
	}
	if isPlainRead(r.Method, api) {
		return nil
	}
	if api == "/containers/create" && r.Method == http.MethodPost {
		return h.authorizeCreate(r)
	}
	if handled, err := h.authorizeApps(r, api); handled {
		return err
	}
	if match := execPath.FindStringSubmatch(api); match != nil {
		return h.authorizeExec(r, match[1], match[2])
	}
	if match := containerPath.FindStringSubmatch(api); match != nil {
		return h.authorizeContainer(r, match[1], match[2])
	}
	return refuse("%s %s is not a call provisioning makes", r.Method, api)
}

// isPlainRead is the engine calls that carry no body to check and name no container.
func isPlainRead(method, api string) bool {
	switch {
	case api == "/_ping":
		return method == http.MethodGet || method == http.MethodHead
	case api == "/version" || api == "/images/json":
		return method == http.MethodGet
	default:
		return method == http.MethodGet && isImageInspect(api)
	}
}

// pullQueryKeys are the only query keys a pull forwards. The engine reads form-encoded body
// values over the query, and fromSrc imports an image from a URL, so a pull carries no body
// and nothing but these keys.
var pullQueryKeys = []string{fromImageKey, "tag", "platform"}

// fromImageKey names the image a pull fetches.
const fromImageKey = "fromImage"

// authorizeImagePull admits a pull of one named image and narrows the request to exactly that.
func authorizeImagePull(r *http.Request) error {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return refuse("an image pull carries no body")
	}
	query := r.URL.Query()
	if len(query[fromImageKey]) != 1 || query.Get(fromImageKey) == "" {
		return refuse("an image pull names exactly one fromImage")
	}
	kept := url.Values{}
	for _, key := range pullQueryKeys {
		if values, ok := query[key]; ok {
			kept[key] = values
		}
	}
	r.URL.RawQuery = kept.Encode()
	r.Body = http.NoBody
	return nil
}

// authorizeCreate checks a container create: its body, the volumes it mounts, any container whose
// network it joins and its restart policy.
func (h *Handler) authorizeCreate(r *http.Request) error {
	names := r.URL.Query()["name"]
	if len(names) != 1 {
		return refuse("a container create names exactly one container")
	}
	return h.checkBody(r, func(body []byte) error {
		if err := h.policy.CheckCreate(names[0], body); err != nil {
			return err
		}
		if err := h.requireGVisorForUnconfinedSeccomp(r.Context(), body); err != nil {
			return err
		}
		var volumes createVolumes
		if err := json.Unmarshal(body, &volumes); err != nil {
			return refuse("container create body: %v", err)
		}
		if err := h.requireVolumes(r.Context(), volumes); err != nil {
			return err
		}
		if err := h.requireManagedJoin(r.Context(), body); err != nil {
			return err
		}
		if err := h.requireLimiterTarget(r.Context(), body); err != nil {
			return err
		}
		if err := h.requireVolumesFromSource(r.Context(), body); err != nil {
			return err
		}
		return h.holdRestartPolicy(r, body)
	})
}

func (h *Handler) authorizeContainer(r *http.Request, id, action string) error {
	if id == "create" || id == "json" {
		return refuse("%s /containers/%s is not a call provisioning makes", r.Method, id)
	}
	kind, ok := containerRoutes[r.Method+" "+action]
	if !ok {
		return refuse("%s /containers/{id}%s is not a call provisioning makes", r.Method, action)
	}
	if kind == routeStats {
		return h.authorizeStats(r, id)
	}
	target, err := h.managed(r.Context(), id)
	if err != nil {
		return err
	}
	if err := h.refuseByPurpose(r, id, action, target); err != nil {
		return err
	}
	switch kind {
	case routeExecCreate:
		return h.authorizeExecCreate(r, isTenantContainer(target.Labels))
	case routeRename:
		return h.authorizeRename(r, target)
	}
	return h.authorizeLifecycle(r, id, action)
}

// refuseByPurpose refuses what a container's purpose rules out: the egress limiter takes no exec or
// archive, a shared volume's filler is never started, and archives are narrowed by authorizeArchive.
func (h *Handler) refuseByPurpose(r *http.Request, id, action string, target managedContainer) error {
	if h.policy.isLimiterContainer(target) && (action == "/exec" || action == "/archive") {
		return refuse("the egress limiter takes no %s", strings.TrimPrefix(action, "/"))
	}
	if r.Method == http.MethodPost && action == "/start" && target.Labels[SharedFillLabel] == "true" {
		return refuse("container %s fills a shared volume and is never started", id)
	}
	if action == "/archive" {
		return h.authorizeArchive(r, target)
	}
	return nil
}

// authorizeRename admits a rename to a name the policy allows. Setting a container aside for a recreate is
// admitted only from the very name it is set aside under, so no other database can be parked under a name
// whose volumes a create may then take.
func (h *Handler) authorizeRename(r *http.Request, target managedContainer) error {
	names := r.URL.Query()["name"]
	if len(names) != 1 {
		return refuse("a rename names exactly one name")
	}
	if err := h.policy.CheckRename(names[0]); err != nil {
		return err
	}
	if baseName(names[0]) != baseName(target.Name) {
		return refuse("%s may be renamed only to or from its own name with a set-aside suffix", target.Name)
	}
	return nil
}

// setAsideSuffix is what a major upgrade or a recreate adds to the name of the container it sets aside.
var setAsideName = regexp.MustCompile(`^(.+-(?:postgres|documentdb|mysql))(?:-pre-(?:upgrade|recreate)-[a-z0-9-]+)?$`)

// baseName is a container's name without a set-aside suffix; a name of another shape is its own base.
func baseName(name string) string {
	if match := setAsideName.FindStringSubmatch(name); match != nil {
		return match[1]
	}
	return name
}

// requireVolumesFromSource refuses a create that takes the volumes of a container that is not a stopped, managed
// one: the container a recreate set aside.
func (h *Handler) requireVolumesFromSource(ctx context.Context, body []byte) error {
	var create struct {
		HostConfig struct{ VolumesFrom []string }
	}
	if err := json.Unmarshal(body, &create); err != nil {
		return refuse("container create body: %v", err)
	}
	for _, source := range create.HostConfig.VolumesFrom {
		parked, err := h.managed(ctx, source)
		if err != nil {
			return err
		}
		if parked.Running {
			return refuse("volumes-from %s is running; a recreate takes the volumes of a stopped container", source)
		}
	}
	return nil
}

// authorizeLifecycle holds a start or stop back while the restart guard says so.
func (h *Handler) authorizeLifecycle(r *http.Request, id, action string) error {
	if h.restarts == nil {
		return nil
	}
	switch r.Method + " " + action {
	case "POST /start":
		return h.beforeStart(r.Context(), id)
	case "POST /stop":
		return h.beforeStop(r, id)
	}
	return nil
}

// authorizeExecCreate checks the body of an exec create: its options, then the command it runs.
func (h *Handler) authorizeExecCreate(r *http.Request, tenant bool) error {
	return h.checkBody(r, func(body []byte) error {
		if err := CheckExecCreate(body); err != nil {
			return err
		}
		return CheckExecCommand(body, tenant)
	})
}

func (h *Handler) authorizeExec(r *http.Request, id, action string) error {
	allowed := (action == "start" && r.Method == http.MethodPost) ||
		(action == "json" && r.Method == http.MethodGet)
	if !allowed {
		return refuse("%s /exec/{id}/%s is not a call provisioning makes", r.Method, action)
	}
	var exec struct{ ContainerID string }
	if err := h.inspect(r.Context(), "/exec/"+id+"/json", &exec); err != nil {
		return err
	}
	return h.requireManaged(r.Context(), exec.ContainerID)
}

func (h *Handler) requireManaged(ctx context.Context, id string) error {
	_, err := h.managedLabels(ctx, id)
	return err
}

// managedContainer is what the proxy reads of a container provisioning manages.
type managedContainer struct {
	Name     string
	Running  bool
	Labels   map[string]string
	Image    string
	Networks []string
	// Volumes are the named volumes the container mounts.
	Volumes []string
}

// managedLabels are the labels of a container provisioning manages; any other is refused.
func (h *Handler) managedLabels(ctx context.Context, id string) (map[string]string, error) {
	managed, err := h.managed(ctx, id)
	return managed.Labels, err
}

func (h *Handler) managed(ctx context.Context, id string) (managedContainer, error) {
	var container struct {
		Name   string
		State  struct{ Running bool }
		Config struct {
			Labels map[string]string
			Image  string
		}
		NetworkSettings struct{ Networks map[string]json.RawMessage }
		Mounts          []struct{ Type, Name string }
	}
	if err := h.inspect(ctx, "/containers/"+url.PathEscape(id)+"/json", &container); err != nil {
		return managedContainer{}, err
	}
	if container.Config.Labels[h.policy.ManagedLabel] != "true" {
		return managedContainer{}, fmt.Errorf("%w: %s", errNotManaged, id)
	}
	networks := make([]string, 0, len(container.NetworkSettings.Networks))
	for name := range container.NetworkSettings.Networks {
		networks = append(networks, name)
	}
	var volumes []string
	for _, mounted := range container.Mounts {
		if mounted.Type == "volume" && mounted.Name != "" {
			volumes = append(volumes, mounted.Name)
		}
	}
	return managedContainer{Name: strings.TrimPrefix(container.Name, "/"), Running: container.State.Running, Labels: container.Config.Labels, Image: container.Config.Image, Networks: networks, Volumes: volumes}, nil
}

// requireManagedJoin refuses a create that joins the network namespace of a
// container provisioning does not manage, such as a platform service.
func (h *Handler) requireManagedJoin(ctx context.Context, body []byte) error {
	target := NetnsJoinTarget(body)
	if target == "" {
		return nil
	}
	return h.requireManaged(ctx, target)
}

// inspect reads an engine object the proxy needs to decide on a call. A try that gets no answer, whether it
// timed out or the connection failed (refused, reset, EOF), is repeated up to inspectAttempts times, since
// a read changes nothing; an answer of any kind, a 404 or an error status included, ends it.
func (h *Handler) inspect(ctx context.Context, apiPath string, into any) error {
	var err error
	for attempt := 0; attempt < inspectAttempts && ctx.Err() == nil; attempt++ {
		var answered bool
		answered, err = h.inspectOnce(ctx, apiPath, into)
		if answered {
			return err
		}
		log.Printf("engine proxy: inspect %s: try %d of %d got no answer: %v", logsafe.Value(apiPath), attempt+1, inspectAttempts, err)
	}
	return err
}

// inspectOnce is one try; answered is false when the engine gave none within the time.
func (h *Handler) inspectOnce(ctx context.Context, apiPath string, into any) (answered bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, h.inspectTimeout)
	defer cancel()
	target := *h.target
	target.Path = apiPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return true, err
	}
	resp, err := h.transport.RoundTrip(req)
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", apiPath, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return true, errNoSuchThing
	}
	if resp.StatusCode != http.StatusOK {
		return true, fmt.Errorf("inspect %s: engine answered %d", apiPath, resp.StatusCode)
	}
	return true, json.NewDecoder(io.LimitReader(resp.Body, maxCreateBody)).Decode(into)
}

func (h *Handler) checkBody(r *http.Request, check func([]byte) error) error {
	checked, err := h.readCanonicalBody(r)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(checked))
	r.ContentLength = int64(len(checked))
	// The slot is free again: a check may inspect the engine, and an engine that is slow must not hold
	// the slots other bodies wait for.
	return check(checked)
}

// readCanonicalBody reads and decodes a body while holding one of the bounded body-check slots; the
// memory the slots bound is the decode's, and it is gone when this returns.
func (h *Handler) readCanonicalBody(r *http.Request) ([]byte, error) {
	timer := time.NewTimer(h.bodyCheckWait)
	defer timer.Stop()
	select {
	case h.bodyChecks <- struct{}{}:
		defer func() { <-h.bodyChecks }()
	case <-timer.C:
		return nil, errBusy
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	body, err := h.readBody(r)
	if err != nil {
		return nil, err
	}
	if len(body) > maxCreateBody {
		return nil, refuse("request body is larger than %d bytes", maxCreateBody)
	}
	return canonicalBody(body)
}

// responseControlKey carries the connection's controller, which owns the read deadline.
type responseControlKey struct{}

// readBody reads the request body within bodyReadTimeout from now. The deadline is lifted once the
// body is in, so the streams that follow on the connection are not bound by it; after a failure it
// stays, so the server does not wait on the rest of a body it has given up on.
func (h *Handler) readBody(r *http.Request) ([]byte, error) {
	control, _ := r.Context().Value(responseControlKey{}).(*http.ResponseController)
	armed := control != nil && control.SetReadDeadline(time.Now().Add(h.bodyReadTimeout)) == nil
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCreateBody+1))
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, errSlowBody
	}
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if armed {
		_ = control.SetReadDeadline(time.Time{})
	}
	return body, nil
}

func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusForbidden
	switch {
	case errors.Is(err, errFirewallDown), errors.Is(err, errBridgeUnfenced), errors.Is(err, errBusy):
		status = http.StatusServiceUnavailable
	case errors.Is(err, errSlowBody):
		status = http.StatusRequestTimeout
	case errors.Is(err, errNoSuchThing):
		status = http.StatusNotFound
	case !errors.Is(err, ErrRefused) && !errors.Is(err, errNotManaged):
		status = http.StatusBadGateway
	}
	log.Printf("engine proxy: %d %s %s: %s", status, logsafe.Value(r.Method), logsafe.Value(r.URL.Path), logsafe.Value(err.Error()))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
}

// stripVersion drops the /v1.NN prefix the API accepts on every path.
func stripVersion(raw string) string {
	if match := versionPrefix.FindStringSubmatch(raw); match != nil {
		return match[1]
	}
	return raw
}

// isImageInspect is GET /images/{name}/json: what an image declares, such as its VOLUMEs.
func isImageInspect(api string) bool {
	name, found := strings.CutPrefix(api, "/images/")
	name, suffixed := strings.CutSuffix(name, "/json")
	return found && suffixed && name != "" && !strings.Contains(name, "..")
}
