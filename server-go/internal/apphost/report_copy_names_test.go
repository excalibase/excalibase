package apphost

import "testing"

// Reports written before copies had a name of their own start each line with the pod's (EXC-1070).
func TestAStoredReportNamesCopiesAsNewOnesDo(t *testing.T) {
	report := &DeployReport{LogTail: "web-api-5d9c7b8f66-x2k4q: boom\nweb-api-5d9c7b8f66-p9zzt: at main.go: line 3\ncopy-x2k4q: kept\nmy own line web-api-5d9c7b8f66-x2k4q: inside"}
	report.nameCopies()
	want := "copy-x2k4q: boom\ncopy-p9zzt: at main.go: line 3\ncopy-x2k4q: kept\nmy own line web-api-5d9c7b8f66-x2k4q: inside"
	if report.LogTail != want {
		t.Errorf("got %q", report.LogTail)
	}
	var none *DeployReport
	none.nameCopies()
}
