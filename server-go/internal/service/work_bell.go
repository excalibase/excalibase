package service

import (
	"github.com/nats-io/nats.go"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// workChanged is the subject that tells every server to look at the queue now. Its text is the project, nothing else.
const workChanged = "work.changed"

// RingWork is called after a job was saved or changed. It never waits and answers nothing: every server looks at the table
// every two seconds, so a lost message costs that long.
func (p *PolicyChangePublisher) RingWork(projectID string) {
	if p.Connected() && domain.ValidDBEndpointLabel(projectID) {
		_ = p.nc.Publish(workChanged, []byte(projectID))
	}
}

// HearWork calls wake for each message, also after the bus was away. Without a bus it does nothing.
func (p *PolicyChangePublisher) HearWork(wake func(projectID string)) error {
	if p == nil || p.nc == nil {
		return nil
	}
	_, err := p.nc.Subscribe(workChanged, func(m *nats.Msg) {
		if project := string(m.Data); domain.ValidDBEndpointLabel(project) {
			wake(project)
		}
	})
	return err
}
