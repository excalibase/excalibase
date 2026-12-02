package service

import (
	"reflect"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestAppSubject_CarriesTheDiskMountPath(t *testing.T) {
	app := &apphost.App{Disk: &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}}
	if got := appSubject(app, "img", nil, "", "create").DiskMounts; !reflect.DeepEqual(got, []string{"/data"}) {
		t.Errorf("DiskMounts = %v", got)
	}
	if got := appSubject(&apphost.App{}, "img", nil, "", "create").DiskMounts; len(got) != 0 {
		t.Errorf("an app without a disk has no mounts, got %v", got)
	}
}
