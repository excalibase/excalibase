package sitebuilds

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// MaxPreviewSecretBytes bounds the value of an own preview secret.
const MaxPreviewSecretBytes = 8192

// PreviewVariableInput is one entry of the set as an Admin sends it. For an own secret, Value is the new secret
// value; left out, the stored one is kept. Nothing else carries a secret.
type PreviewVariableInput struct {
	Name  string          `json:"name"`
	From  string          `json:"from"`
	Kind  apphost.VarKind `json:"kind,omitempty"`
	Value *string         `json:"value,omitempty"`
}

// SetAppPreviewVariables replaces what the app's previews run with. Secret values go to the vault first and the
// set is saved after; secrets that left the set are deleted last. A vault failure leaves the old set untouched. A
// failure of the save after the writes leaves the list as it was, but a secret that kept its name already holds its
// new value: the next successful save or retry settles it, and previews read values only at their next push.
func (s *Service) SetAppPreviewVariables(ctx context.Context, projectID, appID string, inputs []PreviewVariableInput) (PreviewSettings, error) {
	connection, err := s.previewApp(ctx, projectID, appID)
	if err != nil {
		return PreviewSettings{}, err
	}
	stored, writes, err := s.previewSetFrom(ctx, projectID, appID, connection.Previews.Variables, inputs)
	if err != nil {
		return PreviewSettings{}, err
	}
	for _, write := range writes {
		if err := s.apps.PreviewSecrets.PutPreviewSecret(write.ref, write.value); err != nil {
			return PreviewSettings{}, fmt.Errorf("keep a preview secret: %w", err)
		}
	}
	if err := s.store.SaveAppPreviewVariables(ctx, projectID, appID, stored); err != nil {
		return PreviewSettings{}, err
	}
	s.forgetPreviewSecrets(projectID, appID, connection.Previews.Variables, stored)
	return s.AppPreviewSettings(ctx, projectID, appID)
}

type secretWrite struct {
	ref   apphost.SecretRef
	value string
}

// previewSetFrom is the set to store and the secret values to write, refusing what a preview may not have.
func (s *Service) previewSetFrom(ctx context.Context, projectID, appID string, held []apphost.PreviewVariable, inputs []PreviewVariableInput) ([]apphost.PreviewVariable, []secretWrite, error) {
	stored := make([]apphost.PreviewVariable, 0, len(inputs))
	var writes []secretWrite
	for _, input := range inputs {
		variable := apphost.PreviewVariable{Name: input.Name, From: input.From, Kind: input.Kind, Value: input.Value}
		if variable.From == apphost.PreviewFromOwn && variable.Kind == apphost.KindSecret {
			write, err := s.secretChange(projectID, appID, input, held)
			if err != nil {
				return nil, nil, err
			}
			if write != nil {
				writes = append(writes, *write)
			}
			variable.Value = nil
		}
		stored = append(stored, variable)
	}
	if err := errors.Join(apphost.ValidatePreviewVariables(stored), apphost.CheckReservedPreviewVariables(held, stored)); err != nil {
		return nil, nil, &InputError{Reason: err.Error()}
	}
	if err := s.checkShared(projectID, appID, stored); err != nil {
		return nil, nil, err
	}
	return stored, writes, nil
}

// secretChange is the write an own secret asks for, or none when it keeps its stored value.
func (s *Service) secretChange(projectID, appID string, input PreviewVariableInput, held []apphost.PreviewVariable) (*secretWrite, error) {
	if s.apps.PreviewSecrets == nil {
		return nil, &InputError{Reason: "this install cannot keep a preview secret"}
	}
	if input.Value == nil {
		kept := slices.ContainsFunc(held, func(old apphost.PreviewVariable) bool {
			return old.Name == input.Name && old.From == apphost.PreviewFromOwn && old.Kind == apphost.KindSecret
		})
		if !kept {
			return nil, &InputError{Reason: fmt.Sprintf("preview secret %q has no value yet: send one", input.Name)}
		}
		return nil, nil
	}
	if *input.Value == "" || len(*input.Value) > MaxPreviewSecretBytes {
		return nil, &InputError{Reason: fmt.Sprintf("preview secret %q needs a value of 1 to %d bytes", input.Name, MaxPreviewSecretBytes)}
	}
	if apphost.HasSharedRef(*input.Value) {
		return nil, &InputError{Reason: fmt.Sprintf("preview secret %q: %s", input.Name, apphost.ErrPreviewVariableNotShareable)}
	}
	return &secretWrite{ref: apphost.AppPreviewSecretRef(projectID, appID, input.Name), value: *input.Value}, nil
}

// checkShared refuses a shared name the app does not have, or one that must never reach a preview.
func (s *Service) checkShared(projectID, appID string, set []apphost.PreviewVariable) error {
	parent, err := s.apps.Apps.Get(projectID, appID)
	if err != nil {
		return err
	}
	if parent == nil {
		return apphost.ErrAppNotFound
	}
	if _, err := apphost.PreviewEnv(parent, "check", set); err != nil {
		if errors.Is(err, apphost.ErrPreviewVariableNotShareable) || errors.Is(err, apphost.ErrPreviewParentVariableMissing) {
			return &InputError{Reason: err.Error()}
		}
		return err
	}
	return nil
}

// forgetPreviewSecrets deletes the vault entry of every own secret that is no longer in the set. A failure is
// logged: the value is unreachable from any preview once the set no longer names it.
func (s *Service) forgetPreviewSecrets(projectID, appID string, before, after []apphost.PreviewVariable) {
	if s.apps.PreviewSecrets == nil {
		return
	}
	for _, old := range before {
		if old.From != apphost.PreviewFromOwn || old.Kind != apphost.KindSecret {
			continue
		}
		stillThere := slices.ContainsFunc(after, func(now apphost.PreviewVariable) bool {
			return now.Name == old.Name && now.From == apphost.PreviewFromOwn && now.Kind == apphost.KindSecret
		})
		if !stillThere {
			if err := s.apps.PreviewSecrets.DeletePreviewSecret(apphost.AppPreviewSecretRef(projectID, appID, old.Name)); err != nil {
				log.Printf("ERROR: forget preview secret %s of app %s: %v", old.Name, appID, err)
			}
		}
	}
}
