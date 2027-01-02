package apphost

import (
	"errors"
	"net/url"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrNoRoute marks an app that cannot be given a hostname.
var ErrNoRoute = errors.New("app route")

// platformProjectPrefix is dropped from the hostname: every platform project id carries it.
const platformProjectPrefix = "proj-"

// Route is where apps are reachable: <app-name>-<short-project-id>.<Domain>.
type Route struct {
	Domain string
	TLS    bool
}

// Hostname is unique because the app name is unique per project and the project id is unique.
func (r Route) Hostname(appName, projectID string) (string, error) {
	if r.Domain == "" {
		return "", domain.Refuse(ErrNoRoute, "no app domain configured")
	}
	if err := routeName(appName); err != nil {
		return "", domain.Refuse(ErrNoRoute, "%s", err.Error())
	}
	label := appName + "-" + strings.TrimPrefix(projectID, platformProjectPrefix)
	if problems := validation.IsDNS1123Label(label); len(problems) > 0 {
		return "", domain.Refuse(ErrNoRoute, "%q is not a DNS label: %s", label, strings.Join(problems, "; "))
	}
	host := label + "." + r.Domain
	if problems := validation.IsDNS1123Subdomain(host); len(problems) > 0 {
		return "", domain.Refuse(ErrNoRoute, "%q is not a hostname: %s", host, strings.Join(problems, "; "))
	}
	return host, nil
}

func (r Route) URL(appName, projectID string) (string, error) {
	host, err := r.Hostname(appName, projectID)
	if err != nil {
		return "", err
	}
	return r.HostURL(host), nil
}

// HostURL is the address of a host on this route.
func (r Route) HostURL(host string) string {
	scheme := "https"
	if !r.TLS {
		scheme = "http"
	}
	return (&url.URL{Scheme: scheme, Host: host}).String()
}
