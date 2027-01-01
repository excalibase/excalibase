package k8s

import "k8s.io/client-go/util/retry"

// RetryOnConflict runs write again while another writer got in first, and answers what its last run answered. The
// library's own answers nil for a run whose context ended: it takes that for "no tries left" and gives back the last
// conflict, which there was none of, so a write that never happened read as done (EXC-1552).
func RetryOnConflict(write func() error) error {
	var last error
	_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		last = write()
		return last
	})
	return last
}
