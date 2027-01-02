package k8s

import (
	"errors"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
)

// errNotSeenGone is why a removal keeps its record.
var errNotSeenGone = errors.New("its parts were not seen to be gone, so the record stays for the next try")

// keepRecordUnlessGone makes a removal keep Helm's record of the release when its wait ends with an error (EXC-1626).
// Helm drops the record also then, and the next removal finds none and answers "gone" without looking.
func keepRecordUnlessGone(config *action.Configuration) {
	if client, ok := config.KubeClient.(*kube.Client); ok {
		config.KubeClient = &removalWatch{Client: client, releases: config.Releases}
	}
}

type removalWatch struct {
	*kube.Client
	releases *storage.Storage
}

func (w *removalWatch) WaitForDelete(parts kube.ResourceList, limit time.Duration) error {
	err := w.Client.WaitForDelete(parts, limit)
	if err != nil {
		w.releases.Driver = recordStays{w.releases.Driver}
	}
	return err
}

// recordStays is a store of releases that drops none.
type recordStays struct{ driver.Driver }

func (recordStays) Delete(string) (*release.Release, error) { return nil, errNotSeenGone }
