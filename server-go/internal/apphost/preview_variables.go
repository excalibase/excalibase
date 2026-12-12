package apphost

import (
	"errors"
	"fmt"
	"slices"
)

// The variables of an app's previews (EXC-660 phase 5). A preview starts with none: it gets exactly what an
// Admin names here, and never the parent's environment wholesale.
const (
	// PreviewFromApp shares the parent's variable of that name, copied at each preview deploy.
	PreviewFromApp = "app"
	// PreviewFromOwn is a variable only previews have.
	PreviewFromOwn = "own"

	// MaxPreviewVariables bounds one app's preview set.
	MaxPreviewVariables = 50
	// MaxPreviewValueBytes bounds an own literal.
	MaxPreviewValueBytes = 4096
)

var (
	// ErrPreviewVariableNotShareable is a parent variable that must not reach a preview: a reference, which
	// points at the project's own database.
	ErrPreviewVariableNotShareable = errors.New("that variable points at the project's database or its shared variables and is never shared with a preview")
	// ErrPreviewParentVariableMissing is a shared name the parent no longer has.
	ErrPreviewParentVariableMissing = errors.New("the app has no such variable to share")
)

// PreviewVariable is one entry of the set. A shared one (From app) has no kind and no value: both come from
// the parent at deploy. An own literal has a value; an own secret has none here, its value lives in the vault.
type PreviewVariable struct {
	Name  string  `json:"name"`
	From  string  `json:"from"`
	Kind  VarKind `json:"kind,omitempty"`
	Value *string `json:"value,omitempty"`
}

// ValidatePreviewVariables holds the set to the rules that keep a preview from getting more than was named.
func ValidatePreviewVariables(vars []PreviewVariable) error {
	if len(vars) > MaxPreviewVariables {
		return fmt.Errorf("at most %d preview variables are allowed", MaxPreviewVariables)
	}
	seen := make(map[string]bool, len(vars))
	for _, variable := range vars {
		if err := ValidateEnvName(variable.Name); err != nil {
			return err
		}
		if seen[variable.Name] {
			return fmt.Errorf("duplicate preview variable: %q", variable.Name)
		}
		seen[variable.Name] = true
		if err := validatePreviewShape(variable); err != nil {
			return err
		}
	}
	return nil
}

func validatePreviewShape(variable PreviewVariable) error {
	switch variable.From {
	case PreviewFromApp:
		if variable.Kind != "" || variable.Value != nil {
			return fmt.Errorf("preview variable %q is shared from the app: it carries no kind or value of its own", variable.Name)
		}
	case PreviewFromOwn:
		return validateOwnPreviewVariable(variable)
	default:
		return fmt.Errorf("preview variable %q: from is %q or %q", variable.Name, PreviewFromApp, PreviewFromOwn)
	}
	return nil
}

func validateOwnPreviewVariable(variable PreviewVariable) error {
	switch variable.Kind {
	case KindLiteral:
		if variable.Value == nil || len(*variable.Value) > MaxPreviewValueBytes {
			return fmt.Errorf("preview variable %q needs a value of at most %d bytes", variable.Name, MaxPreviewValueBytes)
		}
		if HasSharedRef(*variable.Value) {
			return notShareable(variable.Name)
		}
	case KindSecret:
		if variable.Value != nil {
			return fmt.Errorf("preview variable %q is a secret: its value is set apart and never stored here", variable.Name)
		}
	default:
		return fmt.Errorf("preview variable %q is a literal or a secret", variable.Name)
	}
	return nil
}

// AppPreviewSecretRef is where the value of an own preview secret waits, beside the parent's own entries and
// never inside them: a preview deploy copies it to the preview app's entry.
func AppPreviewSecretRef(projectID, parentAppID, name string) SecretRef {
	return SecretRef{Path: AppSecretPrefix(projectID, parentAppID) + "preview-env/" + name, Key: AppSecretValueKey}
}

// SecretCopy is one vault value a preview deploy moves to the preview app's own entry.
type SecretCopy struct {
	From SecretRef
	To   SecretRef
}

// BuiltPreviewEnv is the environment a preview app runs with and the secret values it needs copied.
type BuiltPreviewEnv struct {
	Env    []EnvVar
	Copies []SecretCopy
}

// PreviewEnv builds the environment of the preview app previewAppID from the parent and the set: nothing the set
// does not name, a copy (never the parent's pointer) of each shared literal, and each secret pointing at the
// preview app's own vault entry.
func PreviewEnv(parent *App, previewAppID string, vars []PreviewVariable) (BuiltPreviewEnv, error) {
	built := BuiltPreviewEnv{Env: []EnvVar{}}
	for _, variable := range vars {
		entry, from, err := previewEntry(parent, variable)
		if err != nil {
			return BuiltPreviewEnv{}, err
		}
		if entry.Kind == KindSecret {
			own := AppSecretRef(parent.ProjectID, previewAppID, variable.Name)
			entry.Secret = &own
			built.Copies = append(built.Copies, SecretCopy{From: from, To: own})
		}
		built.Env = append(built.Env, entry)
	}
	return built, nil
}

// previewEntry is the variable as the preview sees it, and for a secret where its value is now.
func previewEntry(parent *App, variable PreviewVariable) (EnvVar, SecretRef, error) {
	if variable.From == PreviewFromOwn {
		entry := EnvVar{Name: variable.Name, Kind: variable.Kind}
		if variable.Kind == KindLiteral {
			entry.Value = variable.Value
			return entry, SecretRef{}, nil
		}
		return entry, AppPreviewSecretRef(parent.ProjectID, parent.ID, variable.Name), nil
	}
	index := slices.IndexFunc(parent.Env, func(held EnvVar) bool { return held.Name == variable.Name })
	if index < 0 {
		return EnvVar{}, SecretRef{}, missingParentVariable(variable.Name)
	}
	held := parent.Env[index]
	switch held.Kind {
	case KindLiteral:
		value := ""
		if held.Value != nil {
			value = *held.Value
		}
		if HasSharedRef(value) {
			return EnvVar{}, SecretRef{}, notShareable(variable.Name)
		}
		return EnvVar{Name: held.Name, Kind: KindLiteral, Value: str(value)}, SecretRef{}, nil
	case KindSecret:
		if held.Secret == nil {
			return EnvVar{}, SecretRef{}, missingParentVariable(variable.Name)
		}
		return EnvVar{Name: held.Name, Kind: KindSecret}, *held.Secret, nil
	}
	return EnvVar{}, SecretRef{}, notShareable(variable.Name)
}

func str(value string) *string { return &value }

func missingParentVariable(name string) error {
	return fmt.Errorf("%w: %s", ErrPreviewParentVariableMissing, name)
}

func notShareable(name string) error {
	return fmt.Errorf("%w: %s", ErrPreviewVariableNotShareable, name)
}
