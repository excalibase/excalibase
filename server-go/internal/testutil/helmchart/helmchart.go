// Package helmchart downloads the Helm charts live tests install.
package helmchart

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/download"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/cli"
)

// Fetch downloads a chart from a repository and returns the path of the archive.
// It tries again by the rule of package download.
func Fetch(t testing.TB, repoURL, name, version string) string {
	t.Helper()
	path, err := fetch(cli.New(), repoURL, name, version, time.Sleep)
	if err != nil {
		t.Fatalf("fetch %s chart %s: %v", name, version, err)
	}
	return path
}

func fetch(settings *cli.EnvSettings, repoURL, name, version string, sleep func(time.Duration)) (string, error) {
	locate := action.ChartPathOptions{RepoURL: repoURL, Version: version}
	var path string
	err := download.Retry(func() (err error) {
		path, err = locate.LocateChart(name, settings)
		return err
	}, sleep)
	return path, err
}
