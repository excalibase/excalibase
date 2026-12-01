package domain

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	containerKeyPattern = regexp.MustCompile(`^prj-[a-z2-7]{12}$`)
	serviceKindPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	serviceKeyPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
	secretNamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
)

// ServiceVaultPath is where one secret of one service of a project container
// lives: projects/{container}/services/{kind}/{service}/{secret}. Every part is
// checked, so no input can reach another service's path or leave the tree.
// Database credentials keep their own path, projects/{database id}/credentials/...
func ServiceVaultPath(containerID, kind, serviceID, secret string) (string, error) {
	for _, part := range []struct {
		name, value string
		pattern     *regexp.Regexp
	}{
		{"container id", containerID, containerKeyPattern},
		{"service kind", kind, serviceKindPattern},
		{"service id", serviceID, serviceKeyPattern},
		{"secret name", secret, secretNamePattern},
	} {
		if !part.pattern.MatchString(part.value) {
			return "", fmt.Errorf("vault path: invalid %s %q", part.name, part.value)
		}
	}
	return "projects/" + containerID + "/services/" + kind + "/" + serviceID + "/" + secret, nil
}

// IsContainerID reports whether id is a project container id (prj- plus 12
// base32 characters). Any other id is a database id, whichever spelling.
func IsContainerID(id string) bool { return containerKeyPattern.MatchString(id) }

// IsDatabaseVaultPath reports whether path is under a database's own credentials.
func IsDatabaseVaultPath(path string) bool {
	rest, found := strings.CutPrefix(path, "projects/")
	if !found {
		return false
	}
	id, tail, found := strings.Cut(rest, "/")
	return found && !strings.HasPrefix(id, "prj-") && strings.HasPrefix(tail, "credentials/")
}
