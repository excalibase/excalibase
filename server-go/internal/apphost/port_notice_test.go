package apphost

import (
	"slices"
	"testing"
)

func TestPortNotice_SaysWhatToDo(t *testing.T) {
	const check = "heck the port in its settings, and that it listens on 0.0.0.0, not only on 127.0.0.1."
	for name, tt := range map[string]struct {
		image         []int32
		yet, deadline string
	}{
		"the image names another port": {[]int32{80},
			"Your app runs, but nothing answers on port 8080 yet. Its image names port 80: if your app listens there, change the port to 80 and deploy again. If it is still starting, wait.",
			"Your app did not answer on port 8080, although it was running. Its image names port 80: if your app listens there, change the port to 80 and deploy again."},
		"the image names several": {[]int32{80, 443, 1000, 2000, 3000, 4000},
			"Your app runs, but nothing answers on port 8080 yet. Its image names ports 80, 443, 1000, 2000 and 3000: if your app listens on one of them, change the port to it and deploy again. If it is still starting, wait.",
			"Your app did not answer on port 8080, although it was running. Its image names ports 80, 443, 1000, 2000 and 3000: if your app listens on one of them, change the port to it and deploy again."},
		"the image names this port": {[]int32{80, 8080},
			"Your app runs, but nothing answers on port 8080 yet. If it is still starting, wait. Otherwise c" + check,
			"Your app did not answer on port 8080, although it was running. C" + check},
		"the image names none": {nil,
			"Your app runs, but nothing answers on port 8080 yet. If it is still starting, wait. Otherwise c" + check,
			"Your app did not answer on port 8080, although it was running. C" + check},
	} {
		t.Run(name, func(t *testing.T) {
			if got := NewPortNotice(8080, tt.image).Message; got != tt.yet {
				t.Errorf("notice:\n%s\nwant\n%s", got, tt.yet)
			}
			if got := PortFailure(8080, tt.image); got != tt.deadline {
				t.Errorf("failure:\n%s\nwant\n%s", got, tt.deadline)
			}
		})
	}
}

func TestExposedPorts_ReadsTheTCPPortsAnImageNames(t *testing.T) {
	for name, tt := range map[string]struct {
		exposed []string
		want    []int32
	}{
		"names none":                   {nil, nil},
		"sorted by number":             {[]string{"8080/tcp", "443/tcp", "80/tcp"}, []int32{80, 443, 8080}},
		"no protocol is TCP":           {[]string{"3000"}, []int32{3000}},
		"the protocol in capitals":     {[]string{"3000/TCP"}, []int32{3000}},
		"one port named twice":         {[]string{"3000", "3000/tcp"}, []int32{3000}},
		"UDP alone":                    {[]string{"53/udp"}, nil},
		"UDP beside TCP":               {[]string{"53/udp", "53/tcp", "9000/sctp"}, []int32{53}},
		"the last port there is":       {[]string{"65535/tcp"}, []int32{65535}},
		"no port a program can have":   {[]string{"0/tcp", "65536/tcp", "-1/tcp"}, nil},
		"words, a range and no number": {[]string{"http/tcp", "8000-8010/tcp", "/tcp", ""}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			exposed := map[string]struct{}{}
			for _, port := range tt.exposed {
				exposed[port] = struct{}{}
			}
			if got := ExposedPorts(exposed); !slices.Equal(got, tt.want) {
				t.Errorf("ExposedPorts(%v) = %v, want %v", tt.exposed, got, tt.want)
			}
		})
	}
}
