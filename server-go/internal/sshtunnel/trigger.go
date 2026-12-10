package sshtunnel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// NotifyChannel is the Postgres channel the database triggers notify on when
// something a live tunnel depends on changes. Every control-plane replica
// listens, so a change made through any replica reaches the bastion.
const NotifyChannel = "ssh_tunnel_events"

// TriggerKind is what changed.
type TriggerKind string

// The changes that can end a live tunnel (EXC-966 section 3.3).
const (
	KindKeyRevoked       TriggerKind = "key_revoked"
	KindMemberRemoved    TriggerKind = "member_removed"
	KindRoleChanged      TriggerKind = "role_changed"
	KindUserSuspended    TriggerKind = "user_suspended"
	KindOrgSuspended     TriggerKind = "org_suspended"
	KindSwitchChanged    TriggerKind = "switch_changed"
	KindAllowListChanged TriggerKind = "allow_list_changed"
	KindProjectChanged   TriggerKind = "project_changed"
	KindBanChanged       TriggerKind = "ban_changed"
	// KindNumberDrawn announces a number a replica drew for itself (a resync, or a late closure
	// sent again), so every replica's cursor moves past it in commit order. It names no change.
	KindNumberDrawn TriggerKind = "number_drawn"
)

// Trigger is one change. Subject is the id the kind names: a key id, a user
// id, the id of the user who owns a suspended org, or a project id. Seq is the
// change's number from the database sequence, the same on every replica.
type Trigger struct {
	Kind    TriggerKind
	Subject string
	Seq     uint64
}

var errBadTrigger = errors.New("ssh tunnel trigger: not a change this server knows")

type triggerPayload struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Seq     uint64 `json:"seq"`
}

// ParseTrigger reads one notification payload, refusing anything it cannot act on.
func ParseTrigger(payload string) (Trigger, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(payload)))
	decoder.DisallowUnknownFields()
	var raw triggerPayload
	if err := decoder.Decode(&raw); err != nil {
		return Trigger{}, fmt.Errorf("%w: %v", errBadTrigger, err)
	}
	kind := TriggerKind(raw.Kind)
	if raw.Seq == 0 {
		return Trigger{}, errBadTrigger
	}
	if kind == KindNumberDrawn {
		if raw.Subject != "" {
			return Trigger{}, errBadTrigger
		}
		return Trigger{Kind: kind, Seq: raw.Seq}, nil
	}
	if _, known := scopeOf(kind, "x"); !known || raw.Subject == "" {
		return Trigger{}, errBadTrigger
	}
	return Trigger{Kind: kind, Subject: raw.Subject, Seq: raw.Seq}, nil
}

// Scope is the live sessions a change can have affected. Every field narrows;
// a session matching any one is looked at again.
type Scope struct {
	All       bool
	KeyID     string
	UserID    string
	ProjectID string
	// OwnerID is the user who owns the org: every project of that org.
	OwnerID string
}

// Scope is the sessions this change can have affected.
func (t Trigger) Scope() Scope {
	scope, _ := scopeOf(t.Kind, t.Subject)
	return scope
}

func (s Scope) empty() bool { return s == Scope{} }

func scopeOf(kind TriggerKind, subject string) (Scope, bool) {
	switch kind {
	case KindKeyRevoked:
		return Scope{KeyID: subject}, true
	case KindMemberRemoved, KindRoleChanged, KindUserSuspended:
		return Scope{UserID: subject}, true
	case KindOrgSuspended:
		return Scope{OwnerID: subject}, true
	case KindSwitchChanged, KindAllowListChanged, KindProjectChanged, KindBanChanged:
		return Scope{ProjectID: subject}, true
	}
	return Scope{}, false
}
