package main

import "testing"

func TestExecDiskSourceIsAbsentWithoutARuntimeThatMountsNoexec(t *testing.T) {
	if execDiskSource(nil) != nil {
		t.Error("a source was made with no runtime")
	}
}
