package tmpl

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
	"time"
)

// Exit codes of the child. 2 is the Go runtime's own, for a fatal error.
const (
	exitTooSlow = 3
	exitSetup   = 4 // the arguments or limits: the platform's fault
	exitBadJob  = 5 // the job or its answer: the task's fault
)

// WorkerMain is the child process: it limits itself, reads one job, writes one
// reply and returns the exit code. The arguments are the memory limit in bytes,
// then the limits of one expression and of the job in milliseconds.
func WorkerMain(args []string, in io.Reader, out io.Writer) int {
	var limits [3]int
	if len(args) != len(limits) {
		return exitSetup
	}
	for i, arg := range args {
		n, err := strconv.Atoi(arg)
		if err != nil || n <= 0 {
			return exitSetup
		}
		limits[i] = n
	}
	memory, perExpression, perJob := limits[0], time.Duration(limits[1])*time.Millisecond, time.Duration(limits[2])*time.Millisecond
	if err := limitSelf(memory, perJob); err != nil {
		return exitSetup
	}
	// The server kills the child too; this ends it when the server is gone.
	defer time.AfterFunc(perJob+time.Second, func() { os.Exit(exitTooSlow) }).Stop()
	job, err := readJob(in)
	if err != nil {
		return exitBadJob
	}
	reply := evaluate(job, func() func() {
		timer := time.AfterFunc(perExpression, func() { os.Exit(exitTooSlow) })
		return func() { timer.Stop() }
	})
	if err := json.NewEncoder(out).Encode(reply); err != nil {
		return exitBadJob
	}
	return 0
}

// readJob reads a job, with whole numbers as integers: JSON has one number type
// and expressions have two.
func readJob(in io.Reader) (Job, error) {
	var job Job
	decoder := json.NewDecoder(io.LimitReader(in, maxJobBytes))
	decoder.UseNumber()
	if err := decoder.Decode(&job); err != nil {
		return Job{}, err
	}
	for _, m := range []map[string]any{job.Scope.Inputs, job.Scope.Outputs, job.Scope.Tasks, job.Scope.Trigger, job.Scope.Execution} {
		numbers(m)
	}
	for i := range job.Items {
		job.Items[i].Source = numbers(job.Items[i].Source)
	}
	return job, nil
}

// numbers replaces every json.Number inside v, changing maps and lists in place.
func numbers(v any) any {
	switch val := v.(type) {
	case json.Number:
		if n, err := val.Int64(); err == nil {
			return int(n)
		}
		f, err := val.Float64()
		if err != nil {
			return val.String() // larger than any number here: kept as text
		}
		return f
	case map[string]any:
		for key, item := range val {
			val[key] = numbers(item)
		}
	case []any:
		for i, item := range val {
			val[i] = numbers(item)
		}
	}
	return v
}
