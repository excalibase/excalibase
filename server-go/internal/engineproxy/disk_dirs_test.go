package engineproxy

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const hostDiskRoot = "/srv/excalibase-app-disks"

func diskPolicy() Policy {
	policy := appsPolicy()
	policy.AppDiskRoot = hostDiskRoot
	return policy
}

func appDiskBody(t *testing.T, name string, mutate func(map[string]any)) string {
	t.Helper()
	body := map[string]any{
		"Name": name, "Driver": "local",
		"DriverOpts": map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "/" + name},
		"Labels":     map[string]any{"excalibase.managed": "true", "excalibase.app": "a1"},
	}
	if mutate != nil {
		mutate(body)
	}
	return string(mustJSON(t, body))
}

func TestAnAppDiskOnDockerIsPinnedToItsOwnDirectoryUnderTheRoot(t *testing.T) {
	policy := diskPolicy()
	const name = "excalibase-proj-disk-1"
	if err := policy.CheckVolumeCreate([]byte(appDiskBody(t, name, nil))); err != nil {
		t.Fatalf("a pinned app disk refused: %v", err)
	}
	withOpts := func(opts map[string]any) func(map[string]any) {
		return func(b map[string]any) { b["DriverOpts"] = opts }
	}
	cases := map[string]func(map[string]any){
		"no options":         func(b map[string]any) { delete(b, "DriverOpts") },
		"empty options":      withOpts(map[string]any{}),
		"the host root":      withOpts(map[string]any{"type": "none", "o": "bind", "device": "/"}),
		"the disk root":      withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot}),
		"another disk":       withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "/other"}),
		"dot dot":            withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "/../" + name}),
		"double slash":       withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "//" + name}),
		"trailing slash":     withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "/" + name + "/"}),
		"a sibling root":     withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "2/" + name}),
		"a subdirectory":     withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "/" + name + "/x"}),
		"a wrong type":       withOpts(map[string]any{"type": "tmpfs", "o": "bind", "device": hostDiskRoot + "/" + name}),
		"no bind":            withOpts(map[string]any{"type": "none", "o": "rw", "device": hostDiskRoot + "/" + name}),
		"bind with options":  withOpts(map[string]any{"type": "none", "o": "bind,exec", "device": hostDiskRoot + "/" + name}),
		"an extra key":       withOpts(map[string]any{"type": "none", "o": "bind", "device": hostDiskRoot + "/" + name, "size": "1g"}),
		"a miscased key":     withOpts(map[string]any{"type": "none", "o": "bind", "Device": hostDiskRoot + "/" + name}),
		"a missing device":   withOpts(map[string]any{"type": "none", "o": "bind"}),
		"options not a map":  func(b map[string]any) { b["DriverOpts"] = "bind" },
		"a miscased options": func(b map[string]any) { b["driveropts"] = b["DriverOpts"]; delete(b, "DriverOpts") },
	}
	for what, mutate := range cases {
		if err := policy.CheckVolumeCreate([]byte(appDiskBody(t, name, mutate))); err == nil {
			t.Errorf("%s: an unpinned app disk was admitted", what)
		}
	}
}

func TestVolumesThatAreNotAppDisksTakeNoDriverOptionsEvenWithADiskRoot(t *testing.T) {
	policy := diskPolicy()
	database := `{"Name":"excalibase-proj-p1-mysql","Labels":{"excalibase.managed":"true","excalibase.project":"p1"}}`
	if err := policy.CheckVolumeCreate([]byte(database)); err != nil {
		t.Fatalf("a database volume refused: %v", err)
	}
	pinned := `{"Name":"excalibase-proj-p1-mysql","Labels":{"excalibase.managed":"true","excalibase.project":"p1"},` +
		`"DriverOpts":{"type":"none","o":"bind","device":"` + hostDiskRoot + `/excalibase-proj-p1-mysql"}}`
	if err := policy.CheckVolumeCreate([]byte(pinned)); err == nil {
		t.Error("options on a volume that is not an app disk were admitted")
	}
}

// EXC-844: on Docker an app disk with no noexec root would be an executable volume; the proxy refuses it
// rather than admit it quietly. Where the engine mounts the option itself (Podman) no root is wanted.
func TestOnDockerAnAppDiskIsRefusedWhenNoRootIsConfigured(t *testing.T) {
	policy := appsPolicy()
	policy.RequireAppDiskRoot = true
	plain := `{"Name":"excalibase-proj-disk-1","Labels":{"excalibase.managed":"true","excalibase.app":"a1"}}`
	if err := policy.CheckVolumeCreate([]byte(plain)); err == nil {
		t.Error("an app disk was admitted on Docker with no noexec root")
	}
	database := `{"Name":"excalibase-proj-p1-mysql","Labels":{"excalibase.managed":"true","excalibase.project":"p1"}}`
	if err := policy.CheckVolumeCreate([]byte(database)); err != nil {
		t.Errorf("a database volume was refused: %v", err)
	}
	if err := appsPolicy().CheckVolumeCreate([]byte(plain)); err != nil {
		t.Errorf("a Podman proxy refused an app disk: %v", err)
	}
}

func TestWithoutADiskRootAnAppDiskTakesNoDriverOptions(t *testing.T) {
	policy := appsPolicy()
	if err := policy.CheckVolumeCreate([]byte(appDiskBody(t, "excalibase-proj-disk-1", nil))); err == nil {
		t.Error("driver options were admitted with no disk root configured")
	}
}

func newDisks(t *testing.T) (*DiskDirs, string) {
	t.Helper()
	dir := t.TempDir()
	disks, err := OpenDiskDirs(dir, func(*os.File) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disks.Close() })
	return disks, dir
}

func TestDiskDirsMakeOneOpenDirectoryAndRefuseToReuseOne(t *testing.T) {
	disks, dir := newDisks(t)
	if err := disks.Create("excalibase-proj-disk-1"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "excalibase-proj-disk-1"))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o777 {
		t.Fatalf("directory = %v (%v), want a directory with mode 0777", info, err)
	}
	if err := disks.Create("excalibase-proj-disk-1"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a leftover directory was reused: %v", err)
	}
}

func TestDiskDirsRefuseNamesThatLeaveTheRoot(t *testing.T) {
	disks, dir := newDisks(t)
	outside := filepath.Join(filepath.Dir(dir), "outside-"+filepath.Base(dir))
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", ".", "..", "a/b", "../x", "/abs", "a\x00b", "link", strings.Repeat("a", 300)} {
		if err := disks.Create(name); err == nil {
			t.Errorf("create %q was admitted", name)
		}
		if err := disks.Remove(name); err == nil {
			t.Errorf("remove %q was admitted", name)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("a directory outside the root is gone: %v", err)
	}
}

func TestDiskDirsRemoveOnlyAnEmptyDirectory(t *testing.T) {
	disks, dir := newDisks(t)
	if err := disks.Create("excalibase-proj-disk-1"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "excalibase-proj-disk-1", "data")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := disks.Remove("excalibase-proj-disk-1"); err == nil {
		t.Fatal("a directory that holds data was removed")
	}
	_ = os.Remove(file)
	if err := disks.Remove("excalibase-proj-disk-1"); err != nil {
		t.Fatal(err)
	}
	if err := disks.Remove("excalibase-proj-disk-1"); err != nil {
		t.Errorf("removing what is already gone is not an error: %v", err)
	}
}

func TestOpenDiskDirsRefusesARootThatIsNotNoexec(t *testing.T) {
	refuseAll := func(*os.File) error { return errors.New("not noexec") }
	if _, err := OpenDiskDirs(t.TempDir(), refuseAll); err == nil {
		t.Error("a root that is not mounted noexec was opened")
	}
	disks, _ := newDisks(t)
	disks.requireMount = refuseAll
	if err := disks.Create("excalibase-proj-disk-1"); err == nil {
		t.Error("a directory was made while the root was not noexec")
	}
}

func TestTheMountFlagsMustAllBeSet(t *testing.T) {
	all := uint64(noexecMountFlags)
	if missingNoexecFlags(all) != 0 {
		t.Fatal("noexec, nosuid and nodev together were refused")
	}
	for name, flag := range map[string]uint64{"noexec": unix.ST_NOEXEC, "nosuid": unix.ST_NOSUID, "nodev": unix.ST_NODEV} {
		if missingNoexecFlags(all&^flag) == 0 {
			t.Errorf("a mount without %s was accepted", name)
		}
	}
	if missingNoexecFlags(0) == 0 {
		t.Error("a mount with no flags was accepted")
	}
}

// executableHere is true when statfs says the directory lacks any of the three flags, decided without
// the function under test.
func executableHere(t *testing.T, dir string) bool {
	t.Helper()
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		t.Fatal(err)
	}
	return uint64(stat.Flags)&uint64(unix.ST_NOEXEC|unix.ST_NOSUID|unix.ST_NODEV) != uint64(unix.ST_NOEXEC|unix.ST_NOSUID|unix.ST_NODEV)
}

func TestTheRealMountCheckAcceptsANoexecDirectory(t *testing.T) {
	for _, dir := range []string{"/dev/shm", "/run/lock"} {
		if !executableHere(t, dir) {
			if err := RequireNoexecMount(dir); err != nil {
				t.Fatalf("%s is mounted noexec, nosuid and nodev and was refused: %v", dir, err)
			}
			return
		}
	}
	t.Skip("neither /dev/shm nor /run/lock is mounted noexec, nosuid and nodev here")
}

func TestTheRealMountCheckRefusesAnExecutableDirectory(t *testing.T) {
	dir := t.TempDir()
	if !executableHere(t, dir) {
		t.Skip("the temp directory is mounted noexec, nosuid and nodev here")
	}
	if err := RequireNoexecMount(dir); err == nil {
		t.Error("an executable directory passed the mount check")
	}
	if err := RequireNoexecMount("/nonexistent-root"); err == nil {
		t.Error("a missing root passed the mount check")
	}
}

func diskProxy(t *testing.T) (*fakeEngine, string, string) {
	t.Helper()
	engine, handler := newHandlerWith(t, diskPolicy())
	dir := t.TempDir()
	disks, err := OpenDiskDirs(dir, func(*os.File) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disks.Close() })
	proxy := httptest.NewServer(handler.WithDiskDirs(disks))
	t.Cleanup(proxy.Close)
	return engine, proxy.URL, dir
}

func TestCreatingAnAppDiskMakesItsDirectoryFirst(t *testing.T) {
	engine, proxy, dir := diskProxy(t)
	resp := call(t, proxy, http.MethodPost, "/v1.47/volumes/create", appDiskBody(t, "excalibase-proj-disk-1", nil))
	if resp.StatusCode != http.StatusOK || !engine.reached("POST /v1.47/volumes/create") {
		t.Fatalf("create = %d, forwarded %v", resp.StatusCode, engine.forwarded)
	}
	if _, err := os.Stat(filepath.Join(dir, "excalibase-proj-disk-1")); err != nil {
		t.Errorf("no directory for the disk: %v", err)
	}
	again := call(t, proxy, http.MethodPost, "/v1.47/volumes/create", appDiskBody(t, "excalibase-proj-disk-1", nil))
	if again.StatusCode < 400 {
		t.Errorf("a second create over a leftover directory = %d, want a refusal", again.StatusCode)
	}
}

func TestARefusedCreateLeavesNoDirectory(t *testing.T) {
	engine, proxy, dir := diskProxy(t)
	bad := appDiskBody(t, "excalibase-proj-disk-1", func(b map[string]any) { delete(b, "DriverOpts") })
	if resp := call(t, proxy, http.MethodPost, "/v1.47/volumes/create", bad); resp.StatusCode < 400 {
		t.Fatalf("an unpinned disk = %d", resp.StatusCode)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 || engine.reached("POST /v1.47/volumes/create") {
		t.Errorf("a refused create left %v, forwarded %v", entries, engine.forwarded)
	}
}

func TestAnEngineFailureOnCreateRemovesTheDirectory(t *testing.T) {
	engine, proxy, dir := diskProxy(t)
	engine.failVolumeCreate = true
	if resp := call(t, proxy, http.MethodPost, "/v1.47/volumes/create", appDiskBody(t, "excalibase-proj-disk-1", nil)); resp.StatusCode < 400 {
		t.Fatalf("create = %d, want the engine's failure", resp.StatusCode)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a failed create left %v", entries)
	}
}

func TestRemovingAnAppDiskRemovesItsDirectoryOnlyAfterTheEngineDid(t *testing.T) {
	engine, proxy, dir := diskProxy(t)
	engine.volumes = map[string]map[string]string{"excalibase-proj-disk-1": {"excalibase.managed": "true", "excalibase.app": "a1"}}
	if resp := call(t, proxy, http.MethodPost, "/v1.47/volumes/create", appDiskBody(t, "excalibase-proj-disk-1", nil)); resp.StatusCode != http.StatusOK {
		t.Fatal(resp.StatusCode)
	}
	engine.failVolumeDelete = true
	if resp := call(t, proxy, http.MethodDelete, "/v1.47/volumes/excalibase-proj-disk-1", ""); resp.StatusCode < 400 {
		t.Fatalf("delete = %d, want the engine's failure", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, "excalibase-proj-disk-1")); err != nil {
		t.Fatalf("the directory went before the volume did: %v", err)
	}
	engine.failVolumeDelete = false
	if resp := call(t, proxy, http.MethodDelete, "/v1.47/volumes/excalibase-proj-disk-1", ""); resp.StatusCode >= 400 {
		t.Fatalf("delete = %d", resp.StatusCode)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the directory outlived its volume: %v", entries)
	}
}

func TestOrphanDirectoriesAreSweptAndOnesWithDataAreKept(t *testing.T) {
	disks, dir := newDisks(t)
	for _, name := range []string{"excalibase-proj-live", "excalibase-proj-empty", "excalibase-proj-data"} {
		if err := disks.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "excalibase-proj-data", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept, err := disks.RemoveOrphans(func(name string) bool { return name == "excalibase-proj-live" })
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0] != "excalibase-proj-data" {
		t.Errorf("kept with data = %v, want only excalibase-proj-data", kept)
	}
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, entry := range entries {
		left = append(left, entry.Name())
	}
	if strings.Join(left, ",") != "excalibase-proj-data,excalibase-proj-live" {
		t.Errorf("left %v", left)
	}
}

func TestStartupSweepRemovesDirectoriesWhoseVolumeIsGone(t *testing.T) {
	engine, handler := newHandlerWith(t, diskPolicy())
	dir := t.TempDir()
	disks, err := OpenDiskDirs(dir, func(*os.File) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disks.Close() })
	handler.WithDiskDirs(disks)
	engine.volumes = map[string]map[string]string{"excalibase-proj-live": {"excalibase.managed": "true", "excalibase.app": "a1"}}
	for _, name := range []string{"excalibase-proj-live", "excalibase-proj-gone"} {
		if err := disks.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := handler.SweepDiskDirs(t.Context()); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "excalibase-proj-live" {
		t.Errorf("after the sweep: %v", entries)
	}
}

func TestStartupSweepKeepsEverythingWhenTheEngineCannotSay(t *testing.T) {
	engine, handler := newHandlerWith(t, diskPolicy())
	dir := t.TempDir()
	disks, _ := OpenDiskDirs(dir, func(*os.File) error { return nil })
	t.Cleanup(func() { _ = disks.Close() })
	handler.WithDiskDirs(disks)
	engine.brokenVolumes = map[string]bool{"excalibase-proj-x": true}
	if err := disks.Create("excalibase-proj-x"); err != nil {
		t.Fatal(err)
	}
	if err := handler.SweepDiskDirs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a directory was removed on an engine error: %v", entries)
	}
}

func TestUsernsRemapIsReadFromTheEnginesSecurityOptions(t *testing.T) {
	engine, handler := newHandlerWith(t, diskPolicy())
	if remapped, err := handler.EngineUsernsRemapped(t.Context()); err != nil || remapped {
		t.Fatalf("plain engine: remapped=%v err=%v", remapped, err)
	}
	engine.securityOptions = []string{"name=seccomp,profile=builtin", "name=userns"}
	if remapped, err := handler.EngineUsernsRemapped(t.Context()); err != nil || !remapped {
		t.Errorf("userns-remap engine: remapped=%v err=%v", remapped, err)
	}
}

// With an app disk root, an app container mounts a volume only when it is an app disk (made through the
// proxy, so bound under the root) or a shared read-only one; a volume labelled for the project alone, which
// would be an ordinary executable volume, is refused.
func TestWithADiskRootAnAppContainerMountsOnlyAppDisks(t *testing.T) {
	app := map[string]any{"excalibase.project": "p1", "excalibase.app": "a1"}
	cases := []struct {
		name    string
		volume  string
		allowed bool
	}{
		{"its own disk", "excalibase-proj-disk-a1", true},
		{"its project's database volume", "excalibase-proj-p1-mysql", false},
	}
	for _, withRoot := range []bool{true, false} {
		for _, tc := range cases {
			policy := appsPolicy()
			if withRoot {
				policy.AppDiskRoot = hostDiskRoot
			}
			engine, handler := newHandlerWith(t, policy)
			engine.volumes = map[string]map[string]string{
				"excalibase-proj-disk-a1":  {"excalibase.managed": "true", "excalibase.project": "p1", "excalibase.app": "a1"},
				"excalibase-proj-p1-mysql": {"excalibase.managed": "true", "excalibase.project": "p1"},
			}
			proxy := httptest.NewServer(handler)
			t.Cleanup(proxy.Close)
			resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/create?name=excalibase-app-x", mountingCreate(t, app, tc.volume, false))
			want := tc.allowed || !withRoot
			if got := resp.StatusCode == http.StatusOK; got != want {
				t.Errorf("root=%v %s: status %d, allowed=%v want %v", withRoot, tc.name, resp.StatusCode, got, want)
			}
		}
	}
}

func TestWithADiskRootAnAppContainerDeclaresNoAnonymousVolume(t *testing.T) {
	app := map[string]any{"excalibase.project": "p1", "excalibase.app": "a1"}
	for name, edit := range map[string]func(b map[string]any){
		"a declared volume": func(b map[string]any) { b["Volumes"] = map[string]any{"/data": map[string]any{}} },
		"a sourceless mount": func(b map[string]any) {
			hostConfig(b)["Mounts"] = []any{map[string]any{"Type": "volume", "Target": "/data"}}
		},
	} {
		for _, withRoot := range []bool{true, false} {
			policy := appsPolicy()
			if withRoot {
				policy.AppDiskRoot = hostDiskRoot
			}
			_, handler := newHandlerWith(t, policy)
			proxy := httptest.NewServer(handler)
			t.Cleanup(proxy.Close)
			body := string(createBody(t, func(b map[string]any) {
				b["Labels"] = map[string]any{"excalibase.managed": "true", "excalibase.project": app["excalibase.project"], "excalibase.app": app["excalibase.app"]}
				edit(b)
			}))
			resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/create?name=excalibase-app-x", body)
			if refused := resp.StatusCode != http.StatusOK; refused != withRoot {
				t.Errorf("%s with root=%v: status %d", name, withRoot, resp.StatusCode)
			}
		}
	}
}

func TestWithADiskRootAContainerThatIsNotAnAppMayDeclareAVolume(t *testing.T) {
	policy := appsPolicy()
	policy.AppDiskRoot = hostDiskRoot
	_, handler := newHandlerWith(t, policy)
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	body := string(createBody(t, func(b map[string]any) {
		b["Labels"] = map[string]any{"excalibase.managed": "true", "excalibase.project": "p1"}
		b["Volumes"] = map[string]any{"/data": map[string]any{}}
	}))
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-x", body)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("a container with no app label was refused a declared volume: %d", resp.StatusCode)
	}
}

// The mount check is made on the root as it was opened, so a path swapped afterwards is not what is checked.
func TestTheMountCheckLooksAtTheOpenRootNotThePath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "disks")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	opened, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	var checked []os.FileInfo
	disks, err := OpenDiskDirs(dir, func(root *os.File) error {
		info, err := root.Stat()
		checked = append(checked, info)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disks.Close() })
	moved := dir + "-moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := disks.Create("excalibase-proj-disk-1"); err != nil {
		t.Fatal(err)
	}
	if len(checked) != 2 {
		t.Fatalf("the check ran %d times, want at open and at create", len(checked))
	}
	for i, info := range checked {
		if !os.SameFile(info, opened) {
			t.Errorf("check %d looked at a directory that is not the one opened", i)
		}
	}
	if _, err := os.Stat(filepath.Join(moved, "excalibase-proj-disk-1")); err != nil {
		t.Errorf("the directory was not made in the root that was opened: %v", err)
	}
}

// App-build work volumes carry the app label too, but they are scratch space made with no options: they
// are not app disks, so a Docker proxy admits them as plain volumes, and an app never mounts one.
func TestAnAppBuildWorkVolumeIsNotAnAppDisk(t *testing.T) {
	buildVolume := `{"Name":"excalibase-proj-build-b1-work","Driver":"local","Labels":{"excalibase.managed":"true","excalibase.app":"a1","excalibase.build":"b1"}}`
	policy := diskPolicy()
	policy.RequireAppDiskRoot = true
	if err := policy.CheckVolumeCreate([]byte(buildVolume)); err != nil {
		t.Errorf("an app build's work volume was refused: %v", err)
	}
	noRoot := appsPolicy()
	noRoot.RequireAppDiskRoot = true
	if err := noRoot.CheckVolumeCreate([]byte(buildVolume)); err != nil {
		t.Errorf("an app build's work volume was refused with no root: %v", err)
	}
	pinned := `{"Name":"excalibase-proj-build-b1-work","Labels":{"excalibase.managed":"true","excalibase.app":"a1","excalibase.build":"b1"},` +
		`"DriverOpts":{"type":"none","o":"bind","device":"` + hostDiskRoot + `/excalibase-proj-build-b1-work"}}`
	if err := policy.CheckVolumeCreate([]byte(pinned)); err == nil {
		t.Error("a build volume was admitted with driver options")
	}
}

func TestAnAppContainerNeverMountsABuildVolumeButABuildMountsItsOwn(t *testing.T) {
	policy := appsPolicy()
	policy.AppDiskRoot = hostDiskRoot
	engine, handler := newHandlerWith(t, policy)
	engine.volumes = map[string]map[string]string{
		"excalibase-proj-build-b1-work": {"excalibase.managed": "true", "excalibase.project": "p1", "excalibase.app": "a1", "excalibase.build": "b1"},
	}
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	app := map[string]any{"excalibase.project": "p1", "excalibase.app": "a1"}
	build := map[string]any{"excalibase.project": "p1", "excalibase.app": "a1", "excalibase.build": "b1"}
	path := "/v1.47/containers/create?name=excalibase-app-x"
	if resp := call(t, proxy.URL, http.MethodPost, path, mountingCreate(t, app, "excalibase-proj-build-b1-work", false)); resp.StatusCode == http.StatusOK {
		t.Error("an app container mounted a build work volume, which is an executable one")
	}
	if resp := call(t, proxy.URL, http.MethodPost, path, mountingCreate(t, build, "excalibase-proj-build-b1-work", false)); resp.StatusCode != http.StatusOK {
		t.Errorf("a build container was refused its own work volume: %d", resp.StatusCode)
	}
}
