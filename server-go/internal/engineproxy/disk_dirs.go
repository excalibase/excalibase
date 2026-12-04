package engineproxy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"

	"golang.org/x/sys/unix"
)

// AppDiskLabel is what marks a volume as an app's disk, the only kind that is kept in a per-disk
// host directory on Docker (EXC-844).
const AppDiskLabel = "excalibase.app"

// BuildLabel marks an app build's containers and work volume, which carry AppDiskLabel too.
const BuildLabel = "excalibase.build"

// diskDirName is one path element, so a volume name can never leave the root.
var diskDirName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// noexecMountFlags are the statfs flags the disks' root must carry.
const noexecMountFlags = unix.ST_NOEXEC | unix.ST_NOSUID | unix.ST_NODEV

// missingNoexecFlags are the flags of noexecMountFlags that a mount's statfs flags lack.
func missingNoexecFlags(flags uint64) uint64 {
	return noexecMountFlags &^ flags
}

// RequireNoexecMount refuses a directory that is not on a mount with noexec, nosuid and nodev.
func RequireNoexecMount(dir string) error {
	opened, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer opened.Close()
	return RequireNoexecFile(opened)
}

// RequireNoexecFile is the same check on an open directory, so what is checked is what is used.
func RequireNoexecFile(dir *os.File) error {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &stat); err != nil {
		return fmt.Errorf("statfs %s: %w", dir.Name(), err)
	}
	if missing := missingNoexecFlags(uint64(stat.Flags)); missing != 0 {
		return fmt.Errorf("%s is not mounted noexec, nosuid and nodev (flags %#x)", dir.Name(), stat.Flags)
	}
	return nil
}

// DiskDirs makes and removes the per-disk host directories an app disk's volume is bound to. The root
// is opened once and every name is resolved inside it, never through a path, so a symlink a tenant
// plants cannot take a create or remove outside it.
type DiskDirs struct {
	dir          string
	root         *os.Root
	requireMount func(root *os.File) error
}

// OpenDiskDirs opens the root, which must be mounted noexec, nosuid and nodev (requireMount says, on the
// open directory).
func OpenDiskDirs(dir string, requireMount func(root *os.File) error) (*DiskDirs, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open app disk root: %w", err)
	}
	disks := &DiskDirs{dir: dir, root: root, requireMount: requireMount}
	if err := disks.checkMount(); err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return disks, nil
}

// checkMount runs the mount check on the root as opened, not on its path.
func (d *DiskDirs) checkMount() error {
	opened, err := d.root.Open(".")
	if err != nil {
		return fmt.Errorf("app disk root: %w", err)
	}
	defer opened.Close()
	if err := d.requireMount(opened); err != nil {
		return fmt.Errorf("app disk root: %w", err)
	}
	return nil
}

func (d *DiskDirs) Close() error { return d.root.Close() }

// Create makes the directory for one disk, open to the user the app runs as. A directory that exists
// is an error: one left over is never attached to a new volume.
func (d *DiskDirs) Create(name string) error {
	if !diskDirName.MatchString(name) {
		return refuse("%q is not a disk directory name", name)
	}
	if err := d.checkMount(); err != nil {
		return err
	}
	if err := d.root.Mkdir(name, 0o700); err != nil {
		return fmt.Errorf("make the directory of disk %s: %w", name, err)
	}
	if err := d.root.Chmod(name, 0o777); err != nil {
		return errors.Join(fmt.Errorf("open the directory of disk %s: %w", name, err), d.root.Remove(name))
	}
	return nil
}

// Remove deletes one disk's directory if it is empty; one already gone is not an error. The data is
// removed first by the disk tool, which runs as the user that owns it.
func (d *DiskDirs) Remove(name string) error {
	if !diskDirName.MatchString(name) {
		return refuse("%q is not a disk directory name", name)
	}
	info, err := d.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the directory of disk %s: %w", name, err)
	}
	if !info.IsDir() {
		return refuse("%q in the app disk root is not a directory", name)
	}
	if err := d.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the directory of disk %s: %w", name, err)
	}
	return nil
}

// RemoveOrphans removes the empty directories whose volume does not exist and answers the names of
// those that hold data, which are left for a person to look at.
func (d *DiskDirs) RemoveOrphans(volumeExists func(name string) bool) (withData []string, err error) {
	entries, err := fs.ReadDir(d.root.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("list the app disk root: %w", err)
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || volumeExists(name) {
			continue
		}
		switch err := d.root.Remove(name); {
		case err == nil:
		case errors.Is(err, unix.ENOTEMPTY):
			withData = append(withData, name)
		default:
			errs = append(errs, fmt.Errorf("remove orphan %s: %w", name, err))
		}
	}
	return withData, errors.Join(errs...)
}
