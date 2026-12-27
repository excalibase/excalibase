package storage

import "errors"

// ErrInviteInvalid is the one answer for an invite token that is unknown,
// already used or expired, so a caller learns nothing about which.
var ErrInviteInvalid = errors.New("invite link is invalid or has expired")

// ErrAlreadyOrgMember refuses an invite for someone already in the org; the
// invite stays unspent.
var ErrAlreadyOrgMember = errors.New("already a member of this organization")

// ErrOrgTakesNoNewPeople refuses an invite while the organization's accountable owner has a pending account
// deletion. It does not say so: that is the owner's own matter. The invite stays unspent.
var ErrOrgTakesNoNewPeople = errors.New("this organization is not taking new people at the moment, ask the person who invited you")
