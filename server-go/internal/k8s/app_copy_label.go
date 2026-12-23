package k8s

import "strings"

// CopyLabel names one copy of an app for its customer: the last part of the pod's or container's name, which
// tells the copies apart without showing what the platform calls them (EXC-1070).
func CopyLabel(source string) string {
	return "copy-" + source[strings.LastIndex(source, "-")+1:]
}
