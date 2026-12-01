package apphost

import "slices"

// SystemScratchPaths are the directories stock web servers and runtimes write at start-up
// (nginx's client_temp and pid file, Apache's run dir, Node's caches). The root is read-only,
// so each gets a small capped tmpfs of its own, on every runtime; nothing here is meant to be run.
// A tmpfs hides the image's own files, and nginx does not create /var/cache/nginx itself, only
// client_temp inside it, so that directory is mounted as well (a mount inside the /var/cache tmpfs).
var SystemScratchPaths = []string{"/var/cache", "/var/cache/nginx", "/var/run"}

// systemScratchDivisor: each system path gets one eighth of the scratch budget.
const systemScratchDivisor = 8

// IsSystemScratchPath reports whether path is one of SystemScratchPaths, so an image VOLUME
// declared at the same place is not mounted twice.
func IsSystemScratchPath(path string) bool { return slices.Contains(SystemScratchPaths, path) }

// ScratchSizes splits the scratch budget (bytes): each system path gets an eighth, and /tmp
// and the image volumes (others, besides /tmp) share the rest evenly. A zero result means the
// budget is too small to give every mount a size, and the caller must refuse it: size 0 is unlimited.
func ScratchSizes(budget int64, others int) (system, each int64) {
	system = budget / systemScratchDivisor
	each = (budget - system*int64(len(SystemScratchPaths))) / int64(1+others)
	if system < 1 || each < 1 {
		return 0, 0
	}
	return system, each
}
