package edgefn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// The cron jobs a function declares with the library's cronJobs() (EXC-1258). The library is loaded by the runtime
// and is not part of the bundle, so only the runtime's answer to a deploy can say what was declared. That answer comes
// from where the customer's code runs: it is bounded and checked here like anything else a customer sends.

const (
	// MaxReportedCronJobs and maxReportedCronBytes are the runtime's own limits, held again here.
	MaxReportedCronJobs  = 100
	maxReportedCronBytes = 256 * 1024
	maxDeployAnswerBytes = 1024 * 1024
)

// unreadableJobs is how a table that could not be read is reported.
const unreadableJobs = "null"

// ErrCronJobsUnreadable is a declared job table the platform cannot take.
var ErrCronJobsUnreadable = errors.New("the scheduled jobs declared with cronJobs() could not be read, so this version was not put live; " +
	"declare at most 100 jobs and give them plain values (text, numbers and objects)")

// CronReport is what a runtime said of the jobs a module declares. Known is false for a runtime that says nothing.
type CronReport struct {
	Known bool
	Jobs  json.RawMessage
}

func readCronReport(body io.Reader) CronReport {
	answer, err := io.ReadAll(io.LimitReader(body, maxDeployAnswerBytes+1))
	if err != nil {
		return CronReport{}
	}
	if len(answer) > maxDeployAnswerBytes {
		return CronReport{Known: true, Jobs: json.RawMessage(unreadableJobs)}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(answer, &fields) != nil {
		return CronReport{}
	}
	jobs, known := fields["cronJobs"]
	if known && jobs == nil {
		jobs = json.RawMessage(unreadableJobs)
	}
	return CronReport{Known: known, Jobs: jobs}
}

// DeployReporting is Deploy, answering what the runtime says of the module's cron jobs.
func (c *RuntimeClient) DeployReporting(ctx context.Context, deployReq DeployRequest) (CronReport, error) {
	return c.deploy(ctx, deployReq)
}

// ParseReportedCronJobs checks a reported job table as an inline one is checked and returns it in the stored form,
// nil when it names no job. Fields the platform does not know are dropped.
func ParseReportedCronJobs(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > maxReportedCronBytes || string(raw) == unreadableJobs {
		return nil, ErrCronJobsUnreadable
	}
	var jobs []cronJobRecord
	if json.Unmarshal(raw, &jobs) != nil || len(jobs) > MaxReportedCronJobs {
		return nil, ErrCronJobsUnreadable
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	if err := validateCronJobs(jobs); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(jobs))
	for _, job := range jobs {
		if seen[job.Name] {
			return nil, fmt.Errorf("cron job name %.40q is used twice", job.Name)
		}
		seen[job.Name] = true
	}
	out, err := json.Marshal(jobs)
	if err != nil {
		return nil, ErrCronJobsUnreadable
	}
	return out, nil
}

var (
	namedCronImport     = regexp.MustCompile(`import\s*\{[^}]*\bcronJobs\b[^}]*\}\s*from\s*"npm:@excalibase/server[@"]`)
	namespaceLibImport  = regexp.MustCompile(`import\s*\*\s*as\s+\w+\s+from\s*"npm:@excalibase/server[@"]`)
	namespacedCronsCall = regexp.MustCompile(`\.cronJobs\b`)
)

// ImportsCronJobs says whether a bundle takes cronJobs from the library.
func ImportsCronJobs(bundled string) bool {
	return namedCronImport.MatchString(bundled) ||
		(namespaceLibImport.MatchString(bundled) && namespacedCronsCall.MatchString(bundled))
}
