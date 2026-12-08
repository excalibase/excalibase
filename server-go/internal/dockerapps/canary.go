package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Canary on a single host (EXC-919). The canary's copies run in the slot that does not serve; once open, the
// app's route proxies to them beside the serving copies, so the edge spreads requests over both and the canary
// takes about copies/(serving+copies) of them, as on Kubernetes. Its state lives in the app's record, so a
// restart of provisioning loses nothing and the standby sweeps can see a canary is not a standby.

// canaryRecord is a canary of the app: starting (its copies are being made, unrouted) or live (routed).
type canaryRecord struct {
	Slot   string    `json:"slot"`
	Phase  string    `json:"phase"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until,omitzero"`
	Deploy string    `json:"deploy,omitempty"`
	// Serving are the canary's copies the route names beside the app's own while it is live.
	Serving []string `json:"serving,omitempty"`
}

// canaryClosed is a routed canary taken off the route at At, whose copies wait out the drain.
type canaryClosed struct {
	Slot   string    `json:"slot"`
	At     time.Time `json:"at"`
	Deploy string    `json:"deploy,omitempty"`
}

// canaryProxyBlock makes the edge try another copy when one refuses the connection, so a crashed canary fails only what
// it was answering until the sweep ends it. Nothing else is tried again (lb_retry_match matches no request), and no copy
// is marked down: the edge counts a connection closed unanswered as a failure, so a request that crashes its handler,
// tried on each copy in turn, would take the whole app out.
const canaryProxyBlock = " {\n\tlb_try_duration 5s\n\tlb_try_interval 50ms\n\tlb_retry_match {\n\t\tnot path *\n\t}\n}"

// canarySlot is the slot a canary holds, "" for none.
func (r *appRecord) canarySlot() string {
	if r.Canary == nil {
		return ""
	}
	return r.Canary.Slot
}

// canaryRouted reports whether the route names the canary's copies beside the app's own.
func (r *appRecord) canaryRouted() bool {
	return r.Canary != nil && r.Canary.Phase == k8s.CanaryLive
}

// BeginCanary records the slot that does not serve as a starting canary before its copies are written, so no
// standby sweep takes it. A canary already begun in that slot is begun again; one in progress elsewhere is refused.
func (r *Runtime) BeginCanary(_ context.Context, namespace, _, appID string, slot k8s.AppSlot) error {
	name, project, err := r.canaryScope(namespace, slot)
	if err != nil {
		return err
	}
	return r.updateRecord(project, appID, func(record *appRecord) error {
		if record.liveSlot() == name {
			return fmt.Errorf("the %s slot serves the app and cannot run a canary", name)
		}
		if record.Canary != nil && (record.Canary.Slot != name || record.Canary.Phase == k8s.CanaryLive) {
			return k8s.ErrCanaryRunning
		}
		record.Canary = &canaryRecord{Slot: name, Phase: k8s.CanaryStarting, Since: time.Now().UTC()}
		delete(record.Standby, name)
		return nil
	})
}

// OpenCanary routes the started canary's copies beside the serving ones, once every copy runs deployID and
// answers its probe. It refuses a canary that was not begun in that slot.
func (r *Runtime) OpenCanary(ctx context.Context, namespace, _, appID, deployID string, slot k8s.AppSlot, until time.Time) error {
	name, project, err := r.canaryScope(namespace, slot)
	if err != nil {
		return err
	}
	names, err := r.readyCanaryCopies(ctx, project, appID, deployID, name)
	if err != nil {
		return err
	}
	return r.updateRecord(project, appID, func(record *appRecord) error {
		if record.Canary == nil || record.Canary.Slot != name || record.Canary.Phase != k8s.CanaryStarting {
			return fmt.Errorf("%w: no canary was begun in the %s slot", k8s.ErrAppRollout, name)
		}
		record.Canary.Phase, record.Canary.Until, record.Canary.Deploy, record.Canary.Serving = k8s.CanaryLive, until.UTC(), deployID, names
		if record.Pending != nil && record.Pending.Deploy == deployID {
			record.Pending = nil
		}
		delete(record.Standby, name)
		return nil
	})
}

// CloseCanary takes the canary off the app's route and forgets it; its copies stay until they are discarded.
func (r *Runtime) CloseCanary(_ context.Context, namespace, _, appID string) error {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return err
	}
	return r.updateRecord(project, appID, func(record *appRecord) error {
		if record.canaryRouted() {
			record.CanaryClosed = &canaryClosed{Slot: record.Canary.Slot, At: time.Now(), Deploy: record.Canary.Deploy}
		}
		record.forgetPending(record.canarySlot())
		record.Canary = nil
		return nil
	})
}

// forgetPending drops a deploy under way in the slot: a promote's copies coming up, when the canary ends first.
func (r *appRecord) forgetPending(slot string) {
	if slot != "" && r.Pending != nil && r.Pending.Slot == slot {
		r.Pending = nil
	}
}

// draining reports whether slot holds a closed canary the edge may still send requests to.
func (r *Runtime) draining(record *appRecord, slot string, now time.Time) bool {
	return record != nil && record.CanaryClosed != nil && record.CanaryClosed.Slot == slot && now.Before(record.CanaryClosed.At.Add(r.opts.AliasDrain))
}

// waitOutDrain waits until the edge no longer sends requests to a canary closed in slot.
func (r *Runtime) waitOutDrain(ctx context.Context, project, appID, slot string) error {
	record, err := r.recordNow(project, appID)
	if err != nil {
		return err
	}
	now := time.Now()
	if !r.draining(record, slot, now) {
		return nil
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for the closed canary's last requests: %w", ctx.Err())
	case <-time.After(record.CanaryClosed.At.Add(r.opts.AliasDrain).Sub(now)):
		return nil
	}
}

// removeAfterDrain removes a closed canary's copies once the drain has passed. It reads the record when it fires:
// a slot that serves or holds a canary or a deploy by then is left alone. A restart loses it; the standby sweeps
// stamp and stop copies that run unrouted.
func (r *Runtime) removeAfterDrain(project, appID, slot string, wait time.Duration) {
	r.aliasWork.Add(1)
	go func() {
		defer r.aliasWork.Done()
		time.Sleep(wait)
		if err := r.removeDrained(context.Background(), project, appID, slot); err != nil {
			r.warn("app %s: remove the closed canary's copies, the standby sweep will: %v", appID, err)
		}
	}()
}

func (r *Runtime) removeDrained(ctx context.Context, project, appID, slot string) error {
	record, err := r.recordNow(project, appID)
	if err != nil || record == nil {
		return err
	}
	taken := record.liveSlot() == slot || record.canarySlot() == slot || (record.Pending != nil && record.Pending.Slot == slot)
	if closed := record.CanaryClosed; !taken && closed != nil && closed.Slot == slot {
		held, err := r.slotContainers(ctx, project, appID, slot)
		if err != nil {
			return err
		}
		// Only the closed canary's copies: a new deploy may be taking the slot this moment.
		if err := r.retire(ctx, where(held, func(c container.Summary) bool { return c.Labels[labelDeploy] == closed.Deploy })); err != nil {
			return err
		}
	}
	return r.updateRecord(project, appID, func(record *appRecord) error {
		if record.CanaryClosed != nil && record.CanaryClosed.Slot == slot {
			record.CanaryClosed = nil
		}
		return nil
	})
}

// ScaleCanary runs replicas copies of the live canary's deploy in its slot. New copies are not routed: only a
// flip sends them traffic, so a promote that does not get ready changes nothing. Copies past replicas, newest
// first, are removed, but never one the route names. With no workload it only removes copies.
func (r *Runtime) ScaleCanary(ctx context.Context, namespace, _, appID string, scale k8s.CanaryScale) error {
	deployID, replicas, workload := scale.DeployID, scale.Replicas, scale.Workload
	name, project, err := r.canaryScope(namespace, scale.Slot)
	if err != nil {
		return err
	}
	record, err := r.recordNow(project, appID)
	if err != nil {
		return err
	}
	if record == nil || record.Canary == nil || record.Canary.Slot != name || record.Canary.Phase != k8s.CanaryLive || record.Canary.Deploy != deployID {
		return fmt.Errorf("%w: deploy %s is not the app's live canary", k8s.ErrAppRollout, deployID)
	}
	held, err := r.slotContainers(ctx, project, appID, name)
	if err != nil {
		return err
	}
	if scale.Workload == nil || int(replicas) < len(held) {
		return r.shrinkCanary(ctx, record, held, int(replicas))
	}
	return r.growCanary(ctx, namespace, workload, deployID, name, held, int(replicas))
}

func (r *Runtime) shrinkCanary(ctx context.Context, record *appRecord, held []container.Summary, replicas int) error {
	slices.SortFunc(held, func(a, b container.Summary) int { return replicaOf(a) - replicaOf(b) })
	extra := where(held[min(replicas, len(held)):], func(c container.Summary) bool { return !slices.Contains(record.Canary.Serving, nameOf(c)) })
	if err := r.retire(ctx, extra); err != nil {
		return err
	}
	return r.updateRecord(record.Project, record.AppID, func(fresh *appRecord) error {
		fresh.forgetPending(record.Canary.Slot)
		return nil
	})
}

func (r *Runtime) growCanary(ctx context.Context, namespace string, workload *k8s.AppWorkload, deployID, slot string, held []container.Summary, replicas int) error {
	if workload.Deployment == nil {
		return errors.New("scale canary: nothing rendered")
	}
	spec, err := r.prepareSpec(ctx, namespace, workload)
	if err != nil {
		return err
	}
	if spec.DeployID != deployID || workloadSlot(workload, spec) != slot {
		return fmt.Errorf("scale canary: the workload is not deploy %s in the %s slot", deployID, slot)
	}
	spec.Slot, spec.NoAlias, spec.Replicas = slot, true, replicas
	// What the canary runs, never a pull: that could be refused, or bring what the tag names by now.
	running := slices.IndexFunc(held, func(c container.Summary) bool { return c.Labels[labelDeploy] == deployID && c.ImageID != "" })
	if running < 0 {
		return fmt.Errorf("%w: the canary has no copy left to take its image from", k8s.ErrAppRollout)
	}
	spec.Image, spec.Pull = held[running].ImageID, nil
	if err := r.updateRecord(spec.Project, spec.AppID, func(record *appRecord) error {
		record.Pending = &pendingDeploy{Deploy: deployID, Replicas: replicas, Slot: slot}
		return nil
	}); err != nil {
		return err
	}
	taken := map[int]bool{}
	for _, summary := range held {
		taken[replicaOf(summary)] = true
	}
	var ids []string
	for replica := 0; len(held)+len(ids) < replicas; replica++ {
		if taken[replica] {
			continue
		}
		id, err := r.createAppContainer(ctx, spec, replica)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	return r.start(ctx, ids)
}

func replicaOf(summary container.Summary) int {
	replica, err := strconv.Atoi(summary.Labels[labelReplica])
	if err != nil {
		return 0
	}
	return replica
}

// Canaries lists the project's canaries from the app records, with a copy that does not run as its problem.
func (r *Runtime) Canaries(ctx context.Context, namespace string, _ time.Time) ([]k8s.CanaryInfo, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return nil, err
	}
	records, err := r.projectRecords(project)
	if err != nil {
		return nil, err
	}
	var list []k8s.CanaryInfo
	var failures []error
	for _, record := range records {
		if record.Canary == nil {
			continue
		}
		info := k8s.CanaryInfo{AppID: record.AppID, AppName: record.AppName, Slot: k8s.AppSlot(record.Canary.Slot),
			Phase: record.Canary.Phase, DeployID: record.Canary.Deploy, Since: record.Canary.Since, Until: record.Canary.Until}
		if info.Phase == k8s.CanaryLive {
			problem, err := r.canaryProblem(ctx, record)
			if err != nil {
				failures = append(failures, fmt.Errorf(errAppFailure, record.AppID, err))
				continue
			}
			info.Problem = problem
		}
		if info.DeployID == "" && record.Pending != nil && record.Pending.Slot == record.Canary.Slot {
			info.DeployID = record.Pending.Deploy
		}
		list = append(list, info)
	}
	return list, errors.Join(failures...)
}

// canaryProblem is why a live canary is unhealthy: a routed copy gone or not running.
func (r *Runtime) canaryProblem(ctx context.Context, record *appRecord) (string, error) {
	held, err := r.slotContainers(ctx, record.Project, record.AppID, record.Canary.Slot)
	if err != nil {
		return "", err
	}
	for _, name := range record.Canary.Serving {
		index := slices.IndexFunc(held, func(c container.Summary) bool { return nameOf(c) == name })
		if index < 0 {
			return "copy " + name + " is gone", nil
		}
		if held[index].State != container.StateRunning {
			return "copy " + name + " is " + string(held[index].State), nil
		}
	}
	return "", nil
}

// readyCanaryCopies are the names of the slot's copies, refused unless there is one and every one runs deployID
// and answers its probe.
func (r *Runtime) readyCanaryCopies(ctx context.Context, project, appID, deployID, slot string) ([]string, error) {
	held, err := r.slotContainers(ctx, project, appID, slot)
	if err != nil {
		return nil, err
	}
	copies := where(held, func(c container.Summary) bool { return c.Labels[labelDeploy] == deployID })
	if len(copies) == 0 || len(copies) != len(held) {
		return nil, fmt.Errorf("%w: the %s slot holds no ready copies of deploy %s", k8s.ErrAppRollout, slot, deployID)
	}
	for _, summary := range copies {
		probe, ok := probeOf(summary.Labels)
		if !isUp(summary) || !ok || !r.probeReady(ctx, summary.ID, probe) {
			return nil, fmt.Errorf("%w: a copy of the canary is not ready to take traffic", k8s.ErrAppRollout)
		}
	}
	return containerNames(copies), nil
}

func (r *Runtime) canaryScope(namespace string, slot k8s.AppSlot) (string, string, error) {
	name, err := validSlotName(slot)
	if err != nil {
		return "", "", fmt.Errorf("canary: %w", err)
	}
	project, err := r.opts.Projects.ProjectOf(namespace)
	return name, project, err
}

// refuseRoutedCanary refuses to remove a slot whose canary the route still names: close it first.
func (r *Runtime) refuseRoutedCanary(project, appID, slot string) error {
	record, err := r.recordNow(project, appID)
	if err != nil || record == nil || record.Canary == nil {
		return err
	}
	if record.Canary.Slot == slot && record.canaryRouted() {
		return fmt.Errorf("the %s slot's canary still takes traffic; close it first", slot)
	}
	return nil
}
