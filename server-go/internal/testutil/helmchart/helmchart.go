// Package helmchart downloads the Helm charts live tests install.
package helmchart

import (
	"errors"
	"io"
	"net"
	"regexp"
	"syscall"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/cli"
)

// retryWaits are the pauses before the second and the third try.
var retryWaits = []time.Duration{2 * time.Second, 5 * time.Second}

// Helm reports an HTTP status only in the text: "failed to fetch <url> : 502 Bad Gateway".
var busyServer = regexp.MustCompile(`failed to fetch \S+ : (429|5\d\d) `)

// Fetch downloads a chart from a repository and returns the path of the archive.
// A download that broke off is tried three times; a wrong answer fails at once.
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
	path, err := locate.LocateChart(name, settings)
	for _, wait := range retryWaits {
		if err == nil || !brokeOff(err) {
			break
		}
		sleep(wait)
		path, err = locate.LocateChart(name, settings)
	}
	return path, err
}

// brokeOff reports whether another try can get a different result.
func brokeOff(err error) bool {
	var network net.Error
	return errors.As(err, &network) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		busyServer.MatchString(err.Error())
}
