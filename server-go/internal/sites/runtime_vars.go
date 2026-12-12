package sites

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/cfworkers"
)

const (
	// maxRuntimeVars leaves room under Cloudflare's 128 variables for the platform's own.
	maxRuntimeVars = 64
	// maxRuntimeVarBytes is Cloudflare's limit for one variable.
	maxRuntimeVarBytes = 5 * 1024
	// PublishableKeyVar is the one platform-prefixed name a site sets itself: keys are shown once, so the platform cannot inject it.
	PublishableKeyVar = "EXCALIBASE_PUBLISHABLE_KEY"
)

// MaxRuntimeVarsBodyBytes bounds a request that sets variables: the most the validator allows (a name of at most
// 128 bytes and a value of at most 5 KB, 64 times), each byte as heavily escaped as JSON can write it (\u00XX,
// six bytes), with room for the JSON around them.
const MaxRuntimeVarsBodyBytes = maxRuntimeVars*(6*(maxRuntimeVarBytes+128)+16) + 4096

// MaxRuntimeVarBodyBytes bounds a request that sets one variable: a value of at most 5 KB, each byte escaped
// to six, with room for the JSON around it.
const MaxRuntimeVarBodyBytes = 6*maxRuntimeVarBytes + 1024

// ErrRuntimeVarLimit is a new variable past the most a site may hold.
var ErrRuntimeVarLimit = errors.New("the site already holds the most variables")

var runtimeVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// reservedRuntimePrefixes are names the platform or OpenNext's storage overrides own.
var reservedRuntimePrefixes = []string{"EXCALIBASE_", "NEXT_INC_CACHE", "NEXT_TAG_CACHE", "NEXT_CACHE_"}

// WORKER_SELF_REFERENCE stays reserved though no site binds it: a namespaced script cannot bind itself (R2), so a user value would only break OpenNext.
var reservedRuntimeNames = map[string]bool{"ASSETS": true, "WORKER_SELF_REFERENCE": true}

// SharedReader resolves one of a project's shared variables. A name it has none for is
// apphost.ErrSharedVariableUnknown.
type SharedReader interface {
	ResolveShared(projectID, name string) (string, error)
}

// ValidateRuntimeVars checks a whole set of variables a server site may be given.
func ValidateRuntimeVars(vars map[string]string) error {
	if len(vars) > maxRuntimeVars {
		return &InputError{Reason: fmt.Sprintf("at most %d variables", maxRuntimeVars)}
	}
	for name, value := range vars {
		if !runtimeVarName.MatchString(name) {
			return &InputError{Reason: fmt.Sprintf("%q is not a variable name (letters, digits and _, not starting with a digit)", name)}
		}
		if runtimeVarReserved(name) {
			return &InputError{Reason: fmt.Sprintf("%s is reserved by the platform", name)}
		}
		if len(value) > maxRuntimeVarBytes {
			return &InputError{Reason: fmt.Sprintf("%s is larger than %d bytes", name, maxRuntimeVarBytes)}
		}
		if _, err := apphost.ExpandShared(value, func(string) (string, error) { return "", nil }); err != nil {
			return &InputError{Reason: fmt.Sprintf("%s: %v", name, err)}
		}
	}
	return nil
}

// bindableName is a name a Worker may be given from a site's own settings: a plain name the platform does not own.
func bindableName(name string) bool {
	return runtimeVarName.MatchString(name) && !runtimeVarReserved(name)
}

func runtimeVarReserved(name string) bool {
	if name == PublishableKeyVar {
		return false
	}
	upper := strings.ToUpper(name)
	if reservedRuntimeNames[upper] {
		return true
	}
	for _, prefix := range reservedRuntimePrefixes {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// SetRuntimeVars replaces a server site's variables; they reach its code with its next deploy.
func (s *Service) SetRuntimeVars(ctx context.Context, projectID, siteID string, vars map[string]string) error {
	site, err := s.runtimeVarSite(ctx, projectID, siteID)
	if err != nil {
		return err
	}
	if err := ValidateRuntimeVars(vars); err != nil {
		return err
	}
	return s.store.SetRuntimeVars(ctx, projectID, site.ID, vars)
}

// SetRuntimeVar sets one variable of a server site and keeps the rest.
func (s *Service) SetRuntimeVar(ctx context.Context, projectID, siteID, name, value string) error {
	site, err := s.runtimeVarSite(ctx, projectID, siteID)
	if err != nil {
		return err
	}
	if err := ValidateRuntimeVars(map[string]string{name: value}); err != nil {
		return err
	}
	err = s.store.SetRuntimeVar(ctx, projectID, site.ID, name, value, maxRuntimeVars)
	if errors.Is(err, ErrRuntimeVarLimit) {
		return &InputError{Reason: fmt.Sprintf("at most %d variables", maxRuntimeVars)}
	}
	return err
}

// DeleteRuntimeVar removes one variable of a server site; a name it does not hold is already gone.
func (s *Service) DeleteRuntimeVar(ctx context.Context, projectID, siteID, name string) error {
	site, err := s.runtimeVarSite(ctx, projectID, siteID)
	if err != nil {
		return err
	}
	if err := ValidateRuntimeVars(map[string]string{name: ""}); err != nil {
		return err
	}
	return s.store.DeleteRuntimeVar(ctx, projectID, site.ID, name)
}

// RuntimeVars answers a server site's variables.
func (s *Service) RuntimeVars(ctx context.Context, projectID, siteID string) (map[string]string, error) {
	site, err := s.runtimeVarSite(ctx, projectID, siteID)
	if err != nil {
		return nil, err
	}
	return s.store.RuntimeVars(ctx, projectID, site.ID)
}

func (s *Service) runtimeVarSite(ctx context.Context, projectID, siteID string) (*Site, error) {
	if !s.Available() {
		return nil, ErrSitesUnavailable
	}
	if err := s.requireKind(ctx, KindServer); err != nil {
		return nil, err
	}
	site, err := s.mustGet(ctx, projectID, siteID)
	if err != nil {
		return nil, err
	}
	if site.Kind != KindServer {
		return nil, &InputError{Reason: "only a server-rendered site has runtime variables"}
	}
	return site, nil
}

// runtimeBindings are the variables a server deploy's code runs with: the platform's
// (ADR 0045 decision 4), then the site's, snapshotted with the deploy. A value that
// names a shared variable is resolved now, from the reference the deploy kept, and
// bound as secret text; a rollback therefore binds the current value. Nothing from
// the repository is bound.
func (s *Service) runtimeBindings(deploy *Deploy) ([]cfworkers.Binding, error) {
	bindings := []cfworkers.Binding{
		{Type: cfworkers.BindingPlainText, Name: "EXCALIBASE_URL", Text: s.options.APIBaseURL},
		{Type: cfworkers.BindingPlainText, Name: "EXCALIBASE_PROJECT_ID", Text: deploy.ProjectID},
	}
	if deploy.Server == nil {
		return bindings, nil
	}
	names := make([]string, 0, len(deploy.Server.RuntimeVars))
	for name := range deploy.Server.RuntimeVars {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		// A stored name can predate a longer reserved list; it must never double or displace a platform binding.
		if !bindableName(name) {
			log.Printf("site project %s: variable %s is reserved or invalid, not bound", deploy.ProjectID, name)
			continue
		}
		binding, err := s.variableBinding(deploy.ProjectID, name, deploy.Server.RuntimeVars[name])
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, binding)
	}
	return bindings, nil
}

func (s *Service) variableBinding(projectID, name, value string) (cfworkers.Binding, error) {
	if !apphost.HasSharedRef(value) {
		return cfworkers.Binding{Type: cfworkers.BindingPlainText, Name: name, Text: value}, nil
	}
	if s.options.Shared == nil {
		return cfworkers.Binding{}, &InputError{Reason: fmt.Sprintf("variable %s uses a shared variable, and this install keeps none", name)}
	}
	resolved, err := apphost.ExpandShared(value, func(shared string) (string, error) { return s.options.Shared.ResolveShared(projectID, shared) })
	if err != nil {
		return cfworkers.Binding{}, &InputError{Reason: fmt.Sprintf("variable %s: %v", name, err)}
	}
	return cfworkers.Binding{Type: cfworkers.BindingSecretText, Name: name, Text: resolved}, nil
}
