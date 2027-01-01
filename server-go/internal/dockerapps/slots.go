package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Blue-green on a single host (EXC-918). A slot is a label on the containers of a deploy: the version that
// serves runs in one, the next version starts in the other, and a flip is one write of the app's route
// file, so the edge moves between two sets of containers that are both running. The old copies stay up,
// unrouted, until their stop time; the stop times live in the app's record on disk, so a restart of
// provisioning loses none, and the same sweep that retires Kubernetes standbys retires these.

// recordExt ends the file an app's record is kept in.
const recordExt = ".json"

// routeExt ends the file an app's route is kept in.
const routeExt = ".caddy"

// errAppFailure names the app a failure belongs to.
const errAppFailure = "app %s: %w"

const (
	slotBlue  = string(k8s.SlotBlue)
	slotGreen = string(k8s.SlotGreen)
)

// slotStop is when the copies of a slot that does not serve may stop. Retiring is set once the sweep has begun
// to end them, with the names it will remove, so a slot written again meanwhile loses nothing; a flip refuses it.
type slotStop struct {
	Until    time.Time `json:"until"`
	Retiring bool      `json:"retiring,omitempty"`
	Retire   []string  `json:"retire,omitempty"`
}

// slotOf is the slot a container runs in; one made before slots ran in blue.
func slotOf(labels map[string]string) string {
	if labels[labelSlot] == slotGreen {
		return slotGreen
	}
	return slotBlue
}

func (r *appRecord) liveSlot() string {
	if r.LiveSlot == slotGreen {
		return slotGreen
	}
	return slotBlue
}

func otherSlotName(slot string) string {
	if slot == slotGreen {
		return slotBlue
	}
	return slotGreen
}

func validSlotName(slot k8s.AppSlot) (string, error) {
	if slot != k8s.SlotBlue && slot != k8s.SlotGreen {
		return "", fmt.Errorf("%q is not a slot", slot)
	}
	return string(slot), nil
}

// workloadSlot is the slot a workload rendered by IntoSlot runs in.
func workloadSlot(workload *k8s.AppWorkload, spec containerSpec) string {
	if workload.Deployment.Name == k8s.AppSlotDeploymentName(spec.AppName, k8s.SlotGreen) {
		return slotGreen
	}
	return slotBlue
}

// liveSlotOf reads the slot that serves; an app with no record serves from blue.
func (r *Runtime) liveSlotOf(project, appID string) (string, error) {
	record, err := r.loadRecord(project, appID)
	if err != nil || record == nil {
		return slotBlue, err
	}
	return record.liveSlot(), nil
}

func (r *Runtime) slotContainers(ctx context.Context, project, appID, slot string) ([]container.Summary, error) {
	list, err := r.listApps(ctx, labelProject, project, labelApp, appID)
	if err != nil {
		return nil, err
	}
	return where(list, func(c container.Summary) bool { return slotOf(c.Labels) == slot }), nil
}

// AppSlotState reads which slot serves, from the app's record, and the deploy each slot's containers run.
func (r *Runtime) AppSlotState(ctx context.Context, namespace string, app *apphost.App) (k8s.AppSlotState, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return k8s.AppSlotState{}, err
	}
	live, err := r.liveSlotOf(project, app.ID)
	if err != nil {
		return k8s.AppSlotState{}, err
	}
	list, err := r.listApps(ctx, labelProject, project, labelApp, app.ID)
	if err != nil {
		return k8s.AppSlotState{}, err
	}
	state := k8s.AppSlotState{Live: k8s.AppSlot(live), Deploys: map[k8s.AppSlot]string{}}
	if record, err := r.recordNow(project, app.ID); err != nil {
		return k8s.AppSlotState{}, err
	} else if record != nil && record.Canary != nil {
		state.Canary, state.CanaryPhase = k8s.AppSlot(record.Canary.Slot), record.Canary.Phase
	}
	newest := map[string]int64{}
	for _, summary := range list {
		slot := slotOf(summary.Labels)
		if created, seen := newest[slot]; !seen || summary.Created > created {
			newest[slot] = summary.Created
			state.Deploys[k8s.AppSlot(slot)] = summary.Labels[labelDeploy]
		}
	}
	return state, nil
}

// AdoptBlueSlot has nothing to do on a single host: a container made before slots runs in blue already.
func (r *Runtime) AdoptBlueSlot(context.Context, string, *apphost.App, time.Duration) error {
	return nil
}

// ApplyAppSlot starts the workload's copies in their slot beside the serving ones. The route does not move,
// and whatever the slot held before is removed first: the idle slot holds one version.
func (r *Runtime) ApplyAppSlot(ctx context.Context, namespace string, workload *k8s.AppWorkload) error {
	if workload == nil || workload.Deployment == nil {
		return errors.New("apply app slot: nothing rendered for a slot")
	}
	spec, err := r.prepareSpec(ctx, namespace, workload)
	if err != nil {
		return err
	}
	if spec.DiskClaim != "" || spec.Replicas == 0 {
		return errors.New("apply app slot: an app with a disk, or with no copies, cannot run in two slots")
	}
	spec.Slot, spec.NoAlias = workloadSlot(workload, spec), true
	live, err := r.liveSlotOf(spec.Project, spec.AppID)
	if err != nil {
		return err
	}
	if spec.Slot == live {
		return fmt.Errorf("the %s slot serves the app and cannot be written", live)
	}
	if spec, err = r.imageToRun(ctx, spec); err != nil {
		return err
	}
	if err := r.waitOutDrain(ctx, spec.Project, spec.AppID, spec.Slot); err != nil {
		return err
	}
	if err := r.clearSlot(ctx, spec.Project, spec.AppID, spec.Slot); err != nil {
		return err
	}
	pending := &pendingDeploy{Deploy: spec.DeployID, Replicas: spec.Replicas, Slot: spec.Slot}
	if err := r.updateRecord(spec.Project, spec.AppID, func(record *appRecord) error {
		record.Pending = pending
		return nil
	}); err != nil {
		return err
	}
	ids, err := r.createReplicas(ctx, spec)
	if err != nil {
		return err
	}
	return r.start(ctx, ids)
}

// clearSlot removes every container the slot holds and forgets its stop time.
func (r *Runtime) clearSlot(ctx context.Context, project, appID, slot string) error {
	held, err := r.slotContainers(ctx, project, appID, slot)
	if err != nil {
		return err
	}
	if err := r.retire(ctx, held); err != nil {
		return err
	}
	return r.updateRecord(project, appID, func(record *appRecord) error {
		delete(record.Standby, slot)
		return nil
	})
}

// FlipAppSlot sends the app's traffic to the slot in one write of its route, once every copy of the workload
// runs and answers its probe. The slot that stopped serving is marked to stay warm until standbyUntil, and the
// slot that serves from now on loses any stop time it carried, in the same write.
func (r *Runtime) FlipAppSlot(ctx context.Context, namespace string, workload *k8s.AppWorkload, to k8s.AppSlot, standbyUntil time.Time) error {
	spec, target, err := r.flipSpec(namespace, workload, to)
	if err != nil {
		return err
	}
	names, err := r.readySlotCopies(ctx, spec, target)
	if err != nil {
		return err
	}
	host, err := r.hostOf(spec)
	if err != nil {
		return err
	}
	otherHeld, err := r.slotContainers(ctx, spec.Project, spec.AppID, otherSlotName(target))
	if err != nil {
		return err
	}
	release, err := r.lockAliases(ctx, spec.Project, spec.AppID)
	if err != nil {
		return err
	}
	defer release()
	if err := r.nameRouted(ctx, spec, names); err != nil {
		return err
	}
	err = r.updateRecord(spec.Project, spec.AppID, func(record *appRecord) error {
		if record.Standby[target].Retiring {
			return fmt.Errorf("%w: the %s slot is being retired", k8s.ErrAppRollout, target)
		}
		record.AppName, record.Port, record.Host, record.Withdrawn = spec.AppName, spec.Port, host, false
		record.DenyWebSocket = spec.DenyWebSocket
		record.Serving, record.Deploy = names, spec.DeployID
		// A flip ends any canary: to its slot it is a promote, away from it there is nothing left to share.
		record.Canary = nil
		record.LiveSlot = ""
		if target == slotGreen {
			record.LiveSlot = slotGreen
		}
		if record.Pending != nil && record.Pending.Deploy == spec.DeployID {
			record.Pending = nil
		}
		record.Standby = markOutgoing(record.Standby, target, len(otherHeld) > 0, standbyUntil)
		record.AliasMoveAfter = time.Now().Add(r.opts.AliasDrain)
		return nil
	})
	if err != nil {
		return err
	}
	r.takeAliasAfterDrain(spec)
	return nil
}

// takeAliasAfterDrain, once the drain has passed, takes the app's name off the copies the record does not route to.
// It runs beside the flip, which must not wait out the drain, and reads the record when it fires: a switch back
// meanwhile changed what is routed. A restart loses it; the sweep does the same from the record.
func (r *Runtime) takeAliasAfterDrain(spec containerSpec) {
	r.aliasWork.Add(1)
	go func() {
		defer r.aliasWork.Done()
		time.Sleep(r.opts.AliasDrain)
		if err := r.reconcileAliases(context.Background(), spec.Project, spec.AppID, time.Now()); err != nil {
			r.warn("app %s: the copies that stopped serving still answer to the app's name, the sweep will fix it: %v", spec.AppID, err)
		}
	}()
}

// nameRouted gives the app's name on the project network to the copies named routed. The caller holds lockAliases.
func (r *Runtime) nameRouted(ctx context.Context, spec containerSpec, routed []string) error {
	copies, err := r.listApps(ctx, labelProject, spec.Project, labelApp, spec.AppID)
	if err != nil {
		return err
	}
	return r.setSlotAliases(ctx, spec, copies, routed, true)
}

// setSlotAliases gives the app's name on the project network to those of copies named routed (add), or takes it off
// the others (not add). Connecting an endpoint again is how an engine changes its aliases.
func (r *Runtime) setSlotAliases(ctx context.Context, spec containerSpec, copies []container.Summary, routed []string, add bool) error {
	alias, err := r.serviceAlias(spec.AppName)
	if err != nil {
		return err
	}
	var failures []error
	for _, summary := range copies {
		if slices.Contains(routed, nameOf(summary)) == add {
			failures = append(failures, r.setAlias(ctx, spec.Project, summary.ID, alias, add))
		}
	}
	return errors.Join(failures...)
}

// lockAliases takes the app's alias lock, so deciding from the record which copies answer to the app's name and moving
// it is one step. It is held across engine calls, so it is per app and waiting for it ends with ctx. Take it before r.mu
// (updateRecord, recordNow) and never while holding r.mu or networkMu.
func (r *Runtime) lockAliases(ctx context.Context, project, appID string) (func(), error) {
	held, _ := r.aliasLocks.LoadOrStore(project+"."+appID, make(chan struct{}, 1))
	lock := held.(chan struct{})
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for the app's name to move: %w", ctx.Err())
	}
}

// setAlias makes one container answer, or not, to the app's name on its project's network. The caller holds lockAliases:
// a second move between the disconnect and the connect would make that connect find the endpoint there.
func (r *Runtime) setAlias(ctx context.Context, project, id, alias string, want bool) error {
	net := r.networkName(project)
	inspect, err := r.engine.ContainerInspect(ctx, id)
	if err != nil {
		return err
	}
	var endpoint *network.EndpointSettings
	if inspect.NetworkSettings != nil {
		endpoint = inspect.NetworkSettings.Networks[net]
	}
	if endpoint != nil && slices.Contains(endpoint.Aliases, alias) == want {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var moveErr error
	if endpoint != nil {
		moveErr = r.takeOffNetwork(ctx, net, id)
	}
	settings := &network.EndpointSettings{}
	if want {
		settings.Aliases = []string{alias}
	}
	// A caller that ends now must not leave the container off its network. Nor must a disconnect that failed: it may
	// have worked and only its answer been lost.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), aliasStepLimit)
	defer cancel()
	err = r.engine.NetworkConnect(ctx, net, id, settings)
	if moveErr != nil && err != nil && alreadyMember(err) {
		return moveErr // it never left, so it keeps the aliases and the cap it had
	}
	if err != nil {
		return errors.Join(moveErr, fmt.Errorf("put %s back on the network: %w", id, err))
	}
	return r.capAgain(ctx, id)
}

// aliasStepLimit bounds taking a container off its network, and putting it back, apart from the caller's own deadline.
const aliasStepLimit = time.Minute

// takeOffNetwork outlives its caller: a request cut half way could still be carried out after the container was put back.
func (r *Runtime) takeOffNetwork(ctx context.Context, net, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), aliasStepLimit)
	defer cancel()
	if err := r.engine.NetworkDisconnect(ctx, net, id, true); err != nil && !notMember(err) {
		return fmt.Errorf("move %s off the network: %w", id, err)
	}
	return nil
}

// capAgain sets the plan's egress cap again on a container that was taken off its network and put back: its
// interface is new, and the cap lived on the old one. A container that cannot be capped is stopped.
func (r *Runtime) capAgain(ctx context.Context, id string) error {
	inspect, err := r.engine.ContainerInspect(ctx, id)
	if err != nil || inspect.ContainerJSONBase == nil || inspect.State == nil || !inspect.State.Running {
		return err
	}
	bits, capped := egressCap(inspect.Config)
	if !capped {
		return nil
	}
	if err := r.shape(ctx, id, bits); err != nil {
		return errors.Join(err, r.stop(context.WithoutCancel(ctx), id))
	}
	return nil
}

// aliasMoveLimit bounds one reconcile of an app's name, so an engine that hangs does not hold the app's lock for ever.
const aliasMoveLimit = 2 * time.Minute

// reconcileAliases puts the app's name on the copies the record routes to and, once the drain has passed, takes it
// off the warm ones. An app that is deploying is left alone.
func (r *Runtime) reconcileAliases(ctx context.Context, project, appID string, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, aliasMoveLimit)
	defer cancel()
	release, err := r.lockAliases(ctx, project, appID)
	if err != nil {
		return err
	}
	defer release()
	// Listed before the record is read: a rolling deploy takes no alias lock, and its copies are not in this list.
	copies, err := r.listApps(ctx, labelProject, project, labelApp, appID)
	if err != nil {
		return err
	}
	record, err := r.recordNow(project, appID)
	if err != nil || record == nil || record.Pending != nil {
		return err
	}
	spec := containerSpec{Project: project, AppID: appID, AppName: record.AppName}
	if err := r.setSlotAliases(ctx, spec, copies, record.Serving, true); err != nil || now.Before(record.AliasMoveAfter) {
		return err
	}
	return r.setSlotAliases(ctx, spec, copies, record.Serving, false)
}

// markOutgoing drops the stop time of the slot that serves from now on and gives the one that stopped serving
// its own, when it still holds copies.
func markOutgoing(stops map[string]slotStop, serving string, outgoingHeld bool, until time.Time) map[string]slotStop {
	delete(stops, serving)
	if !outgoingHeld {
		return stops
	}
	return withStop(stops, otherSlotName(serving), slotStop{Until: until.UTC()})
}

// flipSpec reads the workload a flip is asked for and refuses one that is not for the slot named.
func (r *Runtime) flipSpec(namespace string, workload *k8s.AppWorkload, to k8s.AppSlot) (containerSpec, string, error) {
	target, err := validSlotName(to)
	if err != nil {
		return containerSpec{}, "", fmt.Errorf("flip app slot: %w", err)
	}
	if workload == nil || workload.Deployment == nil {
		return containerSpec{}, "", errors.New("flip app slot: nothing rendered")
	}
	spec, err := specFromWorkload(workload)
	if err != nil {
		return spec, "", err
	}
	if err := r.requireProject(namespace, spec.Project); err != nil {
		return spec, "", err
	}
	if workloadSlot(workload, spec) != target {
		return spec, "", fmt.Errorf("flip app slot: the workload is not the one the %s slot runs", target)
	}
	return spec, target, nil
}

func (r *Runtime) hostOf(spec containerSpec) (string, error) {
	if spec.Port == 0 {
		return "", nil
	}
	return r.opts.Route.Hostname(spec.AppName, spec.Project)
}

// readySlotCopies are the names of the workload's copies in the slot, refused unless every one runs the
// workload's deploy and answers its probe: a slot with fewer cannot take traffic.
func (r *Runtime) readySlotCopies(ctx context.Context, spec containerSpec, slot string) ([]string, error) {
	held, err := r.slotContainers(ctx, spec.Project, spec.AppID, slot)
	if err != nil {
		return nil, err
	}
	copies := where(held, func(c container.Summary) bool { return c.Labels[labelDeploy] == spec.DeployID })
	if spec.Replicas == 0 || len(copies) < spec.Replicas || len(copies) != len(held) {
		return nil, fmt.Errorf("%w: %s has no ready copies of this version to send traffic to", k8s.ErrAppRollout, spec.AppName)
	}
	for _, summary := range copies {
		probe, ok := probeOf(summary.Labels)
		if !isUp(summary) || !ok || !r.probeReady(ctx, summary.ID, probe) {
			return nil, fmt.Errorf("%w: %s has copies that are not ready to take traffic", k8s.ErrAppRollout, spec.AppName)
		}
	}
	return containerNames(copies), nil
}

func withStop(stops map[string]slotStop, slot string, stop slotStop) map[string]slotStop {
	if stops == nil {
		stops = map[string]slotStop{}
	}
	stops[slot] = stop
	return stops
}

// MarkStandby sets when the copies of a slot that does not serve may stop.
func (r *Runtime) MarkStandby(_ context.Context, namespace, _, appID string, slot k8s.AppSlot, until time.Time) error {
	name, err := validSlotName(slot)
	if err != nil {
		return fmt.Errorf("mark standby: %w", err)
	}
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return err
	}
	return r.updateRecord(project, appID, func(record *appRecord) error {
		if record.liveSlot() == name {
			return fmt.Errorf("the %s slot serves the app and cannot be given a time to stop", name)
		}
		if record.canarySlot() == name {
			return fmt.Errorf("the %s slot runs a canary and cannot be given a time to stop", name)
		}
		record.Standby = withStop(record.Standby, name, slotStop{Until: until.UTC(), Retiring: record.Standby[name].Retiring, Retire: record.Standby[name].Retire})
		return nil
	})
}

// StopSlot ends the copies of the slot that does not serve at once.
func (r *Runtime) StopSlot(ctx context.Context, namespace, _, appID string, slot k8s.AppSlot) error {
	return r.removeIdleSlot(ctx, namespace, appID, slot)
}

// DiscardAppSlot removes a slot that never served, or no longer does. The slot that serves cannot be removed.
func (r *Runtime) DiscardAppSlot(ctx context.Context, namespace, _, appID string, slot k8s.AppSlot) error {
	return r.removeIdleSlot(ctx, namespace, appID, slot)
}

func (r *Runtime) removeIdleSlot(ctx context.Context, namespace, appID string, slot k8s.AppSlot) error {
	name, err := validSlotName(slot)
	if err != nil {
		return err
	}
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return err
	}
	live, err := r.liveSlotOf(project, appID)
	if err != nil {
		return err
	}
	if live == name {
		return fmt.Errorf("the %s slot serves the app and cannot be removed", name)
	}
	if err := r.refuseRoutedCanary(project, appID, name); err != nil {
		return err
	}
	record, err := r.recordNow(project, appID)
	if err != nil {
		return err
	}
	if now := time.Now(); r.draining(record, name, now) {
		r.removeAfterDrain(project, appID, name, record.CanaryClosed.At.Add(r.opts.AliasDrain).Sub(now))
		return nil
	}
	if err := r.clearSlot(ctx, project, appID, name); err != nil {
		return err
	}
	return r.updateRecord(project, appID, func(record *appRecord) error {
		record.forgetPending(name)
		if record.canarySlot() == name {
			record.Canary = nil
		}
		return nil
	})
}

// StampUnmarkedStandbys gives every slot that runs copies, does not serve and has no stop time one of now
// plus window. It finishes what a crash between a flip and the write of its stop time left behind.
func (r *Runtime) StampUnmarkedStandbys(ctx context.Context, namespace string, now time.Time, window time.Duration) (int, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return 0, err
	}
	records, err := r.projectRecords(project)
	if err != nil {
		return 0, err
	}
	stamped := 0
	var failures []error
	for _, record := range records {
		stamp, err := r.stampIfUnmarked(ctx, record, now.Add(window))
		if err != nil {
			failures = append(failures, err)
		}
		if stamp {
			stamped++
		}
	}
	return stamped, errors.Join(failures...)
}

func (r *Runtime) stampIfUnmarked(ctx context.Context, record *appRecord, until time.Time) (bool, error) {
	idle := otherSlotName(record.liveSlot())
	held, err := r.slotContainers(ctx, record.Project, record.AppID, idle)
	if err != nil || !slices.ContainsFunc(held, isUp) {
		return false, err
	}
	stamped := false
	err = r.updateRecord(record.Project, record.AppID, func(fresh *appRecord) error {
		if _, marked := fresh.Standby[idle]; marked || otherSlotName(fresh.liveSlot()) != idle || fresh.canarySlot() == idle {
			return nil
		}
		fresh.Standby = withStop(fresh.Standby, idle, slotStop{Until: until.UTC()})
		stamped = true
		return nil
	})
	return stamped, err
}

// RetireExpiredStandbys stops and removes the copies of every slot whose stop time has passed, in the
// project's apps, and returns how many slots it ended. A slot that serves is never touched. It reads the
// records on disk, so a restart of provisioning loses nothing.
func (r *Runtime) RetireExpiredStandbys(ctx context.Context, namespace string, now time.Time) (int, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return 0, err
	}
	records, err := r.projectRecords(project)
	if err != nil {
		return 0, err
	}
	retired := 0
	var failures []error
	for _, record := range records {
		if len(record.Standby) > 0 && record.Pending == nil {
			if err := r.reconcileAliases(ctx, record.Project, record.AppID, now); err != nil {
				failures = append(failures, fmt.Errorf(errAppFailure, record.AppID, err))
			}
		}
		ended, err := r.endExpired(ctx, record, now)
		retired += ended
		failures = append(failures, err)
	}
	return retired, errors.Join(failures...)
}

// endExpired ends the standby slots of one app whose time has passed, or whose retire a restart cut short.
func (r *Runtime) endExpired(ctx context.Context, record *appRecord, now time.Time) (int, error) {
	retired := 0
	var failures []error
	for slot, stop := range record.Standby {
		if record.liveSlot() == slot || (!stop.Retiring && now.Before(stop.Until)) {
			continue
		}
		ended, err := r.endStandby(ctx, record.Project, record.AppID, slot, now)
		if err != nil {
			failures = append(failures, fmt.Errorf(errAppFailure, record.AppID, err))
		}
		if ended {
			retired++
		}
	}
	return retired, errors.Join(failures...)
}

// endStandby ends one slot in three steps: under the record's lock, decide that it ends and name its copies
// (a flip refuses it from then on); remove those copies; forget the stop time. A cut-short run is finished by
// the next sweep from the names the first step wrote.
func (r *Runtime) endStandby(ctx context.Context, project, appID, slot string, now time.Time) (bool, error) {
	held, err := r.slotContainers(ctx, project, appID, slot)
	if err != nil {
		return false, err
	}
	var names []string
	begun := false
	err = r.updateRecord(project, appID, func(record *appRecord) error {
		stop, marked := record.Standby[slot]
		if !marked || record.liveSlot() == slot || record.canarySlot() == slot || (!stop.Retiring && now.Before(stop.Until)) {
			return nil
		}
		if !stop.Retiring {
			stop.Retiring, stop.Retire = true, containerNames(held)
			record.Standby[slot] = stop
		}
		names, begun = stop.Retire, true
		return nil
	})
	if err != nil || !begun {
		return false, err
	}
	doomed := where(held, func(c container.Summary) bool { return slices.Contains(names, nameOf(c)) })
	if err := r.retire(ctx, doomed); err != nil {
		return false, err
	}
	err = r.updateRecord(project, appID, func(record *appRecord) error {
		if stop, marked := record.Standby[slot]; marked && stop.Retiring {
			delete(record.Standby, slot)
		}
		return nil
	})
	return err == nil, err
}

// liveSlots is the slot that serves each of the project's apps, by app id; an app with no record serves from blue.
func (r *Runtime) liveSlots(project string) (map[string]string, error) {
	records, err := r.projectRecords(project)
	if err != nil {
		return nil, err
	}
	lives := make(map[string]string, len(records))
	for _, record := range records {
		lives[record.AppID] = record.liveSlot()
	}
	return lives, nil
}

// RewriteRoutes writes every app's route file again from its record. A record and its route are two files
// written one after the other, so a crash between them leaves the edge on copies the record no longer names,
// and the end of a standby would then remove what the edge routes to. It is the same write each time, so it is
// safe to run at every start. A record that cannot be read or served is logged and skipped: one app's file
// must not stop the platform from starting.
func (r *Runtime) RewriteRoutes() error {
	paths, err := filepath.Glob(filepath.Join(r.opts.RoutesDir, "*"+recordExt))
	if err != nil {
		return err
	}
	for _, path := range paths {
		project, appID, ok := strings.Cut(strings.TrimSuffix(filepath.Base(path), recordExt), ".")
		if !ok {
			continue
		}
		if err := r.updateRecord(project, appID, func(*appRecord) error { return nil }); err != nil {
			r.warn("app %s of project %s: its route was not written again from its record, it is left as it is: %v", appID, project, err)
		}
	}
	return r.markTruncatedRoutes()
}

// markTruncatedRoutes writes the ended line into routes a full disk left empty (endRoute), also those of deleted
// apps, which have no record left to be written from.
func (r *Runtime) markTruncatedRoutes() error {
	paths, err := filepath.Glob(filepath.Join(r.opts.RoutesDir, "*.caddy"))
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || info.Size() != 0 {
			continue
		}
		if err := r.endRoute(path); err != nil {
			r.warn("route %s is left empty: %v", filepath.Base(path), err)
		}
	}
	return nil
}

// recordNow reads an app's record under the lock every write of it takes, so a flip is seen whole or not at all.
func (r *Runtime) recordNow(project, appID string) (*appRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.loadRecord(project, appID)
}
