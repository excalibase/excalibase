package sshtunnel

import "testing"

func TestParseTrigger_ReadsEachKindAndItsSubject(t *testing.T) {
	for payload, want := range map[string]Trigger{
		`{"kind":"key_revoked","subject":"sshk_1","seq":42}`:        {Kind: KindKeyRevoked, Subject: "sshk_1", Seq: 42},
		`{"kind":"member_removed","subject":"user-x","seq":42}`:     {Kind: KindMemberRemoved, Subject: "user-x", Seq: 42},
		`{"kind":"role_changed","subject":"user-x","seq":42}`:       {Kind: KindRoleChanged, Subject: "user-x", Seq: 42},
		`{"kind":"user_suspended","subject":"user-x","seq":42}`:     {Kind: KindUserSuspended, Subject: "user-x", Seq: 42},
		`{"kind":"org_suspended","subject":"user-x","seq":42}`:      {Kind: KindOrgSuspended, Subject: "user-x", Seq: 42},
		`{"kind":"switch_changed","subject":"proj-p","seq":42}`:     {Kind: KindSwitchChanged, Subject: "proj-p", Seq: 42},
		`{"kind":"allow_list_changed","subject":"proj-p","seq":42}`: {Kind: KindAllowListChanged, Subject: "proj-p", Seq: 42},
		`{"kind":"project_changed","subject":"proj-p","seq":42}`:    {Kind: KindProjectChanged, Subject: "proj-p", Seq: 42},
		`{"kind":"ban_changed","subject":"proj-p","seq":42}`:        {Kind: KindBanChanged, Subject: "proj-p", Seq: 42},
		`{"kind":"number_drawn","seq":42}`:                          {Kind: KindNumberDrawn, Seq: 42},
	} {
		got, err := ParseTrigger(payload)
		if err != nil || got != want {
			t.Errorf("%s = %+v, %v; want %+v", payload, got, err, want)
		}
	}
}

func TestParseTrigger_RefusesWhatItCannotUse(t *testing.T) {
	for name, payload := range map[string]string{
		"not json":       `[`,
		"empty":          ``,
		"unknown kind":   `{"kind":"other","subject":"x","seq":1}`,
		"no subject":     `{"kind":"key_revoked","subject":"","seq":1}`,
		"missing":        `{"kind":"key_revoked","seq":1}`,
		"no seq":         `{"kind":"key_revoked","subject":"x"}`,
		"zero seq":       `{"kind":"key_revoked","subject":"x","seq":0}`,
		"unknown field":  `{"kind":"key_revoked","subject":"x","seq":1,"extra":1}`,
		"drawn, no seq":  `{"kind":"number_drawn"}`,
		"drawn, subject": `{"kind":"number_drawn","subject":"x","seq":1}`,
	} {
		if got, err := ParseTrigger(payload); err == nil {
			t.Errorf("%s: parsed %+v", name, got)
		}
	}
}

// Each kind widens the recheck to the sessions it can have changed, and no further.
func TestTriggerScope_NamesWhatEachKindCanChange(t *testing.T) {
	for want, trigger := range map[Scope]Trigger{
		{KeyID: "k"}:     {Kind: KindKeyRevoked, Subject: "k"},
		{UserID: "u"}:    {Kind: KindMemberRemoved, Subject: "u"},
		{UserID: "u2"}:   {Kind: KindRoleChanged, Subject: "u2"},
		{UserID: "u3"}:   {Kind: KindUserSuspended, Subject: "u3"},
		{OwnerID: "o"}:   {Kind: KindOrgSuspended, Subject: "o"},
		{ProjectID: "p"}: {Kind: KindSwitchChanged, Subject: "p"},
		{ProjectID: "q"}: {Kind: KindAllowListChanged, Subject: "q"},
		{ProjectID: "r"}: {Kind: KindProjectChanged, Subject: "r"},
		{ProjectID: "s"}: {Kind: KindBanChanged, Subject: "s"},
	} {
		if got := trigger.Scope(); got != want {
			t.Errorf("%+v scope %+v, want %+v", trigger, got, want)
		}
	}
}
