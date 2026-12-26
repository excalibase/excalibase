package tmpl

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// limitSelf bounds this process. RLIMIT_DATA counts the memory the Go runtime
// actually takes; past it the runtime ends the process.
func limitSelf(memory int, cpu time.Duration) error {
	data := unix.Rlimit{Cur: uint64(memory), Max: uint64(memory)}
	if err := unix.Setrlimit(unix.RLIMIT_DATA, &data); err != nil {
		return err
	}
	seconds := uint64(cpu/time.Second) + 1
	if err := unix.Setrlimit(unix.RLIMIT_CPU, &unix.Rlimit{Cur: seconds * 2, Max: seconds * 2}); err != nil {
		return err
	}
	// Short of memory, the kernel takes this process before the server. Not
	// being able to say so is no reason to refuse the job.
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0o600)
	return nil
}
