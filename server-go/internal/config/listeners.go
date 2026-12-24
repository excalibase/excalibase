package config

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// CheckPublicListener refuses to start without the edge's own listener and
// the edge addresses it believes.
func (c AppConfig) CheckPublicListener() error {
	if c.PublicPort == "" {
		return errors.New("PUBLIC_PORT must be set: the port only the edge reaches")
	}
	if n, err := strconv.Atoi(c.PublicPort); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("PUBLIC_PORT %q is not a port", c.PublicPort)
	}
	if c.PublicPort == c.Port {
		return errors.New("PUBLIC_PORT must differ from PORT: in-cluster callers must not reach the edge's listener")
	}
	if len(c.TrustedProxyCIDRs) == 0 {
		return errors.New("TRUSTED_PROXY_CIDRS must name the edge: the public listener believes X-Forwarded-For only from it")
	}
	return c.checkStudioPort()
}

// loopbackOrigin is a page served on the machine of whoever forwards the port.
var loopbackOrigin = regexp.MustCompile(`^http://(localhost|127\.0\.0\.1):[0-9]{1,5}$`)

// checkStudioPort refuses a Studio listener that would share another listener's port.
func (c AppConfig) checkStudioPort() error {
	if c.StudioLocalOrigin != "" && (c.StudioPort == "" || !loopbackOrigin.MatchString(c.StudioLocalOrigin)) {
		return fmt.Errorf("STUDIO_LOCAL_ORIGIN %q: only a Studio listener takes one, as http://localhost:<port>", c.StudioLocalOrigin)
	}
	if c.StudioPort == "" {
		return nil
	}
	if n, err := strconv.Atoi(c.StudioPort); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("STUDIO_LISTEN_PORT %q is not a port", c.StudioPort)
	}
	if c.StudioPort == c.Port || c.StudioPort == c.PublicPort {
		return errors.New("STUDIO_LISTEN_PORT must differ from PORT and PUBLIC_PORT")
	}
	return nil
}
