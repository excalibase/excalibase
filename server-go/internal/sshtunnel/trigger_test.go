package sshtunnel

import "testing"

func TestParseTrigger_ReadsEachKindAndItsSubject(t *testing.T) {
	for payload, want := range map[string]Trigger{
		`{"kind":"key_revoked","subject":"sshk_1"}`:        {Kind: KindKeyRevoked, Subject: "sshk_1"},
		`{"kind":"member_removed","subject":"user-x"}`:     {Kind: KindMemberRemoved, Subject: "user-x"},
		`{"kind":"role_changed","subject":"user-x"}`:       {Kind: KindRoleChanged, Subject: "user-x"},
		`{"kind":"user_suspended","subject":"user-x"}`:     {Kind: KindUserSuspended, Subject: "user-x"},
		`{"kind":"org_suspended","subject":"user-x"}`:      {Kind: KindOrgSuspended, Subject: "user-x"},
		`{"kind":"switch_changed","subject":"proj-p"}`:     {Kind: KindSwitchChanged, Subject: "proj-p"},
		`{"kind":"allow_list_changed","subject":"proj-p"}`: {Kind: KindAllowListChanged, Subject: "proj-p"},
		`{"kind":"project_changed","subject":"proj-p"}`:    {Kind: KindProjectChanged, Subject: "proj-p"},
		`{"kind":"ban_changed","subject":"proj-p"}`:        {Kind: KindBanChanged, Subject: "proj-p"},
		`{"kind":"closure_added","subject":"17"}`:          {Kind: KindClosureAdded, Subject: "17"},
	} {
		got, err := ParseTrigger(payload)
		if err != nil || got != want {
			t.Errorf("%s = %+v, %v; want %+v", payload, got, err, want)
		}
	}
}

func TestParseTrigger_RefusesWhatItCannotUse(t *testing.T) {
	for name, payload := range map[string]string{
		"not json":          `[`,
		"empty":             ``,
		"unknown kind":      `{"kind":"other","subject":"x"}`,
		"no subject":        `{"kind":"key_revoked","subject":""}`,
		"missing":           `{"kind":"key_revoked"}`,
		"unknown field":     `{"kind":"key_revoked","subject":"x","seq":1}`,
		"closure, no id":    `{"kind":"closure_added"}`,
		"retired kind":      `{"kind":"number_drawn","subject":"x"}`,
		"closure, extra":    `{"kind":"closure_added","subject":"1","extra":1}`,
		"no kind, has subj": `{"subject":"x"}`,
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
		{}:               {Kind: KindClosureAdded, Subject: "1"},
	} {
		if got := trigger.Scope(); got != want {
			t.Errorf("%+v scope %+v, want %+v", trigger, got, want)
		}
	}
}
