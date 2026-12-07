package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"k8s.io/apimachinery/pkg/util/validation"
)

// imageLoadSetting reads where git-built images come from (EXC-677): the largest archive a load may carry and the
// names of the registry of built images, which no pull or create may name. Both or neither: a host that loads
// built images must also refuse to run them by name.
func imageLoadSetting(getenv func(string) string) (int64, []string, error) {
	raw := strings.TrimSpace(getenv("PROXY_IMAGE_LOAD_MAX_BYTES"))
	registries := splitList(getenv("PROXY_BUILT_IMAGE_REGISTRIES"))
	if raw == "" && len(registries) == 0 {
		return 0, nil, nil
	}
	if raw == "" || len(registries) == 0 {
		return 0, nil, errors.New("PROXY_IMAGE_LOAD_MAX_BYTES and PROXY_BUILT_IMAGE_REGISTRIES go together")
	}
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || limit <= 0 {
		return 0, nil, fmt.Errorf("PROXY_IMAGE_LOAD_MAX_BYTES %q is not a positive number of bytes", raw)
	}
	for i, host := range registries {
		registries[i] = strings.ToLower(host)
		if problems := validation.IsDNS1123Subdomain(registries[i]); len(problems) > 0 {
			return 0, nil, fmt.Errorf("PROXY_BUILT_IMAGE_REGISTRIES %q is not a hostname: %s", host, strings.Join(problems, "; "))
		}
	}
	return limit, registries, nil
}

// imageLoadTimeoutSetting reads how long one image load may take; unset is the proxy's default.
func imageLoadTimeoutSetting(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv("PROXY_IMAGE_LOAD_TIMEOUT"))
	if raw == "" {
		return engineproxy.DefaultImageLoadTimeout, nil
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout <= 0 {
		return 0, fmt.Errorf("PROXY_IMAGE_LOAD_TIMEOUT %q is not a positive duration such as 30m", raw)
	}
	return timeout, nil
}
