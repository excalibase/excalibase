package k8s

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// mockSlots is the mock's model of an app's two slots (EXC-918): which one serves, the deploy each runs, and
// the standby time of the one that does not serve. SlotErr makes an operation ("adopt", "apply", "flip",
// "discard", "retire", "state") fail.
type mockSlots struct {
	live      map[string]AppSlot
	deploys   map[string]map[AppSlot]string
	standby   map[string]map[AppSlot]time.Time
	stopped   map[string]map[AppSlot]bool
	canary    map[string]*MockCanary
	noService map[string]bool
	SlotErr   map[string]error
}

func slotKey(namespace, appName string) string { return namespace + "/" + appName }

func (m *MockClient) slotFail(op string) error {
	m.Calls = append(m.Calls, "Slot:"+op)
	return m.slots.SlotErr[op]
}

// SetSlotError makes the next and every later call of the operation fail with err; nil clears it.
func (m *MockClient) SetSlotError(op string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots.SlotErr == nil {
		m.slots.SlotErr = map[string]error{}
	}
	m.slots.SlotErr[op] = err
}

// SetLiveSlot makes the app read as serving from slot.
func (m *MockClient) SetLiveSlot(namespace, appName string, slot AppSlot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots.live == nil {
		m.slots.live = map[string]AppSlot{}
	}
	m.slots.live[slotKey(namespace, appName)] = slot
}

// LiveSlotOf answers which slot the mock has serving the app.
func (m *MockClient) LiveSlotOf(namespace, appName string) AppSlot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.liveOf(slotKey(namespace, appName))
}

func (m *MockClient) liveOf(key string) AppSlot {
	if slot, ok := m.slots.live[key]; ok {
		return slot
	}
	return SlotBlue
}

// SlotDeploy is the deploy a slot runs in the mock, and whether the slot exists.
func (m *MockClient) SlotDeploy(namespace, appName string, slot AppSlot) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.slots.deploys[slotKey(namespace, appName)][slot]
	return id, ok
}

// StandbyUntil is when the slot's standby ends in the mock; zero when it has none.
func (m *MockClient) StandbyUntil(namespace, appName string, slot AppSlot) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.slots.standby[slotKey(namespace, appName)][slot]
}

func (m *MockClient) AppSlotState(_ context.Context, namespace string, app *apphost.App) (AppSlotState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("state"); err != nil {
		return AppSlotState{}, err
	}
	key := slotKey(namespace, app.Name)
	state := AppSlotState{Live: m.liveOf(key), Deploys: map[AppSlot]string{}}
	if canary := m.slots.canary[key]; canary != nil {
		state.Canary, state.CanaryPhase = canary.Slot, canary.Phase
	}
	for slot, id := range m.slots.deploys[key] {
		state.Deploys[slot] = id
	}
	state.NoService = m.slots.noService[key]
	if _, tracked := state.Deploys[SlotBlue]; !tracked {
		if workload := m.AppWorkloads[namespace+"/"+AppObjectName(app.Name)]; workload != nil && workload.Deployment != nil {
			state.Deploys[SlotBlue] = workload.Deployment.Annotations[appDeployAnnotation]
		}
	}
	return state, nil
}

func (m *MockClient) AdoptBlueSlot(_ context.Context, namespace string, app *apphost.App, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("adopt"); err != nil {
		return err
	}
	if m.slots.live == nil {
		m.slots.live = map[string]AppSlot{}
	}
	key := slotKey(namespace, app.Name)
	if _, ok := m.slots.live[key]; !ok {
		m.slots.live[key] = SlotBlue
	}
	if workload := m.AppWorkloads[namespace+"/"+AppObjectName(app.Name)]; workload != nil && workload.Deployment != nil {
		if m.slots.deploys == nil {
			m.slots.deploys = map[string]map[AppSlot]string{}
		}
		if m.slots.deploys[key] == nil {
			m.slots.deploys[key] = map[AppSlot]string{}
		}
		if _, tracked := m.slots.deploys[key][SlotBlue]; !tracked {
			m.slots.deploys[key][SlotBlue] = workload.Deployment.Annotations[appDeployAnnotation]
		}
	}
	return nil
}

func (m *MockClient) ApplyAppSlot(_ context.Context, namespace string, workload *AppWorkload) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("apply"); err != nil {
		return err
	}
	dep := workload.Deployment
	appName := dep.Labels[AppLabelName]
	slot := SlotBlue
	if dep.Name == AppSlotDeploymentName(appName, SlotGreen) {
		slot = SlotGreen
	}
	key := slotKey(namespace, appName)
	if m.slots.deploys == nil {
		m.slots.deploys = map[string]map[AppSlot]string{}
	}
	if m.slots.deploys[key] == nil {
		m.slots.deploys[key] = map[AppSlot]string{}
	}
	m.slots.deploys[key][slot] = dep.Annotations[appDeployAnnotation]
	delete(m.slots.stopped[key], slot)
	m.AppWorkloads[namespace+"/"+dep.Name] = workload
	return nil
}

func (m *MockClient) FlipAppSlot(_ context.Context, namespace string, workload *AppWorkload, to AppSlot, standbyUntil time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("flip"); err != nil {
		return err
	}
	appName := workload.Deployment.Labels[AppLabelName]
	key := slotKey(namespace, appName)
	if m.slots.live == nil {
		m.slots.live = map[string]AppSlot{}
	}
	if replicas := workload.Deployment.Spec.Replicas; replicas != nil && *replicas == 0 {
		return fmt.Errorf("flip app slot: the %s slot has no ready copies to take traffic", to)
	}
	m.slots.live[key] = to
	delete(m.slots.canary, key)
	if err := m.slots.SlotErr["flip-after-move"]; err != nil {
		return err // traffic moved, but the old slot's stop time was not written
	}
	if m.slots.standby == nil {
		m.slots.standby = map[string]map[AppSlot]time.Time{}
	}
	if m.slots.standby[key] == nil {
		m.slots.standby[key] = map[AppSlot]time.Time{}
	}
	delete(m.slots.standby[key], to)
	m.slots.standby[key][otherSlot(to)] = standbyUntil
	if err := m.slots.SlotErr["flip-route"]; err != nil {
		return routeNotWritten(err)
	}
	if err := m.slots.SlotErr["flip-route-once"]; err != nil {
		delete(m.slots.SlotErr, "flip-route-once")
		if then := m.slots.SlotErr["flip-then"]; then != nil {
			m.slots.SlotErr["flip"] = then // the retry fails before it moves anything
		}
		return routeNotWritten(err)
	}
	return nil
}

// StopSlot stops the copies of the slot that does not serve at once, keeping its spec.
func (m *MockClient) StopSlot(_ context.Context, namespace, appName, _ string, slot AppSlot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("stop"); err != nil {
		return err
	}
	key := slotKey(namespace, appName)
	if slot == m.liveOf(key) {
		return fmt.Errorf("the %s slot serves the app and cannot be stopped", slot)
	}
	delete(m.slots.standby[key], slot)
	m.markStopped(key, slot)
	return nil
}

// SlotStopped is whether the slot's copies were stopped by a sweep or a StopSlot.
func (m *MockClient) SlotStopped(namespace, appName string, slot AppSlot) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.slots.stopped[slotKey(namespace, appName)][slot]
}

func (m *MockClient) DiscardAppSlot(_ context.Context, namespace, appName, _ string, slot AppSlot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("discard"); err != nil {
		return err
	}
	key := slotKey(namespace, appName)
	delete(m.slots.deploys[key], slot)
	delete(m.slots.standby[key], slot)
	delete(m.AppWorkloads, namespace+"/"+AppSlotDeploymentName(appName, slot))
	return nil
}

func (m *MockClient) RetireExpiredStandbys(_ context.Context, namespace string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("retire"); err != nil {
		return 0, err
	}
	retired := 0
	for key, slots := range m.slots.standby {
		if !inNamespace(key, namespace) {
			continue
		}
		for slot, until := range slots {
			if !now.Before(until) && slot != m.liveOf(key) && !m.isCanary(key, slot) {
				delete(slots, slot)
				m.markStopped(key, slot)
				retired++
			}
		}
	}
	return retired, nil
}

// SeedSlotDeploy makes the slot read as running the deploy, as a Deployment the platform made earlier would.
func (m *MockClient) SeedSlotDeploy(namespace, appName string, slot AppSlot, deployID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := slotKey(namespace, appName)
	if m.slots.deploys == nil {
		m.slots.deploys = map[string]map[AppSlot]string{}
	}
	if m.slots.deploys[key] == nil {
		m.slots.deploys[key] = map[AppSlot]string{}
	}
	m.slots.deploys[key][slot] = deployID
}

func (m *MockClient) MarkStandby(_ context.Context, namespace, appName, _ string, slot AppSlot, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("mark"); err != nil {
		return err
	}
	key := slotKey(namespace, appName)
	if slot == m.liveOf(key) || m.isCanary(key, slot) {
		return fmt.Errorf("the %s slot serves the app and cannot be given a time to stop", slot)
	}
	m.setStandby(key, slot, until)
	return nil
}

func inNamespace(key, namespace string) bool { return strings.HasPrefix(key, namespace+"/") }

func (m *MockClient) setStandby(key string, slot AppSlot, until time.Time) {
	if m.slots.standby == nil {
		m.slots.standby = map[string]map[AppSlot]time.Time{}
	}
	if m.slots.standby[key] == nil {
		m.slots.standby[key] = map[AppSlot]time.Time{}
	}
	m.slots.standby[key][slot] = until
}

func (m *MockClient) markStopped(key string, slot AppSlot) {
	if m.slots.stopped == nil {
		m.slots.stopped = map[string]map[AppSlot]bool{}
	}
	if m.slots.stopped[key] == nil {
		m.slots.stopped[key] = map[AppSlot]bool{}
	}
	m.slots.stopped[key][slot] = true
}

func (m *MockClient) StampUnmarkedStandbys(_ context.Context, namespace string, now time.Time, window time.Duration) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("stamp"); err != nil {
		return 0, err
	}
	stamped := 0
	for key, slots := range m.slots.deploys {
		if !inNamespace(key, namespace) {
			continue
		}
		for slot := range slots {
			if slot == m.liveOf(key) || m.slots.stopped[key][slot] || m.isCanary(key, slot) {
				continue
			}
			if _, marked := m.slots.standby[key][slot]; !marked {
				m.setStandby(key, slot, now.Add(window))
				stamped++
			}
		}
	}
	return stamped, nil
}

// UnmarkStandby removes a slot's stop time, as a crash between a traffic move and its write would leave it.
func (m *MockClient) UnmarkStandby(namespace, appName string, slot AppSlot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.slots.standby[slotKey(namespace, appName)], slot)
}

// SetNoService makes the app read as having no Service.
func (m *MockClient) SetNoService(namespace, appName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.slots.noService = map[string]bool{slotKey(namespace, appName): true}
}
