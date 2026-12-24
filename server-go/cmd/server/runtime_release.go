package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// runtimeRelease is the release the function runtimes are set by (EXC-1290).
func runtimeRelease() k8s.ReleaseStamp {
	install, revision := config.Release()
	return k8s.ReleaseStamp{Install: install, Revision: revision}
}
