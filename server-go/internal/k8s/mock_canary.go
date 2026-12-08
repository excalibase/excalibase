package k8s

import (
	"context"
	"fmt"
	"time"
)

// MockCanary is the mock's model of an app's canary (EXC-919). Problem makes the sweep read it as unhealthy.
type MockCanary struct {
	AppID   string
	Slot    AppSlot
	Phase   string
	Copies  int32
	Since   time.Time
	Until   time.Time
	Problem string
}

func (m *MockClient) isCanary(key string, slot AppSlot) bool {
	canary := m.slots.canary[key]
	return canary != nil && canary.Slot == slot
}

// CanaryOf answers the mock's canary of the app, nil for none; the copy is the caller's.
func (m *MockClient) CanaryOf(namespace, appName string) *MockCanary {
	m.mu.Lock()
	defer m.mu.Unlock()
	canary := m.slots.canary[slotKey(namespace, appName)]
	if canary == nil {
		return nil
	}
	copied := *canary
	return &copied
}

// SetCanaryProblem makes the app's canary read as unhealthy for the reason given.
func (m *MockClient) SetCanaryProblem(namespace, appName, problem string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if canary := m.slots.canary[slotKey(namespace, appName)]; canary != nil {
		canary.Problem = problem
	}
}

// SetCanarySince moves when the app's canary began, as time passing would.
func (m *MockClient) SetCanarySince(namespace, appName string, since time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if canary := m.slots.canary[slotKey(namespace, appName)]; canary != nil {
		canary.Since = since
	}
}

func (m *MockClient) BeginCanary(_ context.Context, namespace, appName, appID string, slot AppSlot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("canary-begin"); err != nil {
		return err
	}
	key := slotKey(namespace, appName)
	if slot == m.liveOf(key) || !validSlot(slot) {
		return fmt.Errorf("begin canary: %q is not the idle slot", slot)
	}
	if m.slots.canary[key] != nil {
		return ErrCanaryRunning
	}
	if m.slots.canary == nil {
		m.slots.canary = map[string]*MockCanary{}
	}
	m.slots.canary[key] = &MockCanary{AppID: appID, Slot: slot, Phase: CanaryStarting, Since: time.Now().UTC()}
	return nil
}

func (m *MockClient) OpenCanary(_ context.Context, namespace, appName, _, deployID string, slot AppSlot, until time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("canary-open"); err != nil {
		return err
	}
	key := slotKey(namespace, appName)
	canary := m.slots.canary[key]
	if canary == nil || canary.Slot != slot || canary.Phase != CanaryStarting || m.slots.deploys[key][slot] != deployID {
		return fmt.Errorf("%w: the %s slot is not a starting canary of %s", ErrAppRollout, slot, deployID)
	}
	canary.Phase, canary.Until = CanaryLive, until.UTC()
	delete(m.slots.standby[key], slot)
	if workload := m.AppWorkloads[namespace+"/"+AppSlotDeploymentName(appName, slot)]; workload != nil && workload.Deployment.Spec.Replicas != nil {
		canary.Copies = *workload.Deployment.Spec.Replicas
	}
	return nil
}

func (m *MockClient) CloseCanary(_ context.Context, namespace, appName, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("canary-close"); err != nil {
		return err
	}
	delete(m.slots.canary, slotKey(namespace, appName))
	return nil
}

func (m *MockClient) ScaleCanary(_ context.Context, namespace, appName, _ string, scale CanaryScale) error {
	deployID, slot, replicas := scale.DeployID, scale.Slot, scale.Replicas
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("canary-scale"); err != nil {
		return err
	}
	key := slotKey(namespace, appName)
	canary := m.slots.canary[key]
	if canary == nil || canary.Slot != slot || canary.Phase != CanaryLive || m.slots.deploys[key][slot] != deployID {
		return fmt.Errorf("%w: the %s slot is not a live canary of %s", ErrAppRollout, slot, deployID)
	}
	canary.Copies = replicas
	return nil
}

func (m *MockClient) Canaries(_ context.Context, namespace string, _ time.Time) ([]CanaryInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.slotFail("canaries"); err != nil {
		return nil, err
	}
	var out []CanaryInfo
	for key, canary := range m.slots.canary {
		if !inNamespace(key, namespace) {
			continue
		}
		out = append(out, CanaryInfo{AppID: canary.AppID, AppName: key[len(namespace)+1:], Slot: canary.Slot, Phase: canary.Phase,
			DeployID: m.slots.deploys[key][canary.Slot], Since: canary.Since, Until: canary.Until, Problem: canary.Problem})
	}
	return out, nil
}
