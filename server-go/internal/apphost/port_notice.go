package apphost

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// maxNamedPorts bounds how many of an image's ports a sentence names.
const maxNamedPorts = 5

// PortNotice says on a running deploy that the app runs but nothing answers on the port it was given (EXC-1593).
// It ends nothing: an app that is still starting looks the same.
type PortNotice struct {
	Port int32 `json:"port"`
	// ImagePorts are ports the image names, a hint and no proof: many images inherit theirs.
	ImagePorts []int32 `json:"imagePorts,omitempty"`
	// Message is the notice as the customer reads it.
	Message string `json:"message"`
}

func NewPortNotice(port int32, imagePorts []int32) *PortNotice {
	notice := &PortNotice{Port: port, ImagePorts: otherPorts(port, imagePorts)}
	if notice.ImagePorts == nil {
		notice.Message = fmt.Sprintf("Your app runs, but nothing answers on port %d yet. If it is still starting, wait. Otherwise %s",
			port, lowerFirst(checkThePort))
		return notice
	}
	notice.Message = fmt.Sprintf("Your app runs, but nothing answers on port %d yet. %s If it is still starting, wait.",
		port, tryImagePort(notice.ImagePorts))
	return notice
}

// PortFailure is why a deploy failed whose app ran until its time was over and was not reached on port.
func PortFailure(port int32, imagePorts []int32) string {
	hint := checkThePort
	if others := otherPorts(port, imagePorts); others != nil {
		hint = tryImagePort(others)
	}
	return fmt.Sprintf("Your app did not answer on port %d, although it was running. %s", port, hint)
}

const checkThePort = "Check the port in its settings, and that it listens on 0.0.0.0, not only on 127.0.0.1."

func lowerFirst(sentence string) string { return strings.ToLower(sentence[:1]) + sentence[1:] }

// otherPorts are the first ports the image names, or nil when it names none or names the app's own.
func otherPorts(port int32, imagePorts []int32) []int32 {
	if len(imagePorts) == 0 || slices.Contains(imagePorts, port) {
		return nil
	}
	return slices.Clone(imagePorts[:min(len(imagePorts), maxNamedPorts)])
}

func tryImagePort(ports []int32) string {
	if len(ports) == 1 {
		return fmt.Sprintf("Its image names port %d: if your app listens there, change the port to %d and deploy again.", ports[0], ports[0])
	}
	named := make([]string, len(ports))
	for i, port := range ports {
		named[i] = strconv.Itoa(int(port))
	}
	return fmt.Sprintf("Its image names ports %s and %s: if your app listens on one of them, change the port to it and deploy again.",
		strings.Join(named[:len(named)-1], ", "), named[len(named)-1])
}

// ExposedPorts reads the TCP ports of an image's EXPOSE list ("80/tcp"), sorted.
func ExposedPorts[V any](exposed map[string]V) []int32 {
	var ports []int32
	for declared := range exposed {
		number, protocol, _ := strings.Cut(declared, "/")
		port, err := strconv.ParseUint(number, 10, 16)
		if err == nil && port > 0 && (protocol == "" || strings.EqualFold(protocol, "tcp")) {
			ports = append(ports, int32(port))
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}
