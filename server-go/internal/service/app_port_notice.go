package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// notingSilentPort has the wait for a deploy's own copies say on it when the app runs and nothing answers on its
// port (EXC-1593). The wait for a version that is put back is not under it: that one answered before.
func (s *AppDeployService) notingSilentPort(ctx context.Context, deploy *apphost.Deploy) context.Context {
	return k8s.OnPortSilent(ctx, deploy.ImagePorts, func(port int32, imagePorts []int32) {
		s.noteSilentPort(deploy, port, imagePorts...)
	})
}

// noteSilentPort writes the notice, and with port 0 takes it back. It is written only when it changes.
func (s *AppDeployService) noteSilentPort(deploy *apphost.Deploy, port int32, imagePorts ...int32) {
	report := apphost.DeployReport{}
	if deploy.Spec.Report != nil {
		report = *deploy.Spec.Report
	}
	told := int32(0)
	if report.PortNotice != nil {
		told = report.PortNotice.Port
	}
	if told == port {
		return
	}
	report.PortNotice = nil
	if port != 0 {
		report.PortNotice = apphost.NewPortNotice(port, imagePorts)
	}
	s.saveReport(deploy, &report)
}
