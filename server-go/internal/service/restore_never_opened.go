package service

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// ErrNeverOpened is a restored database proven never to have left recovery, so that nobody can have written to
// it: Postgres said its recovery ended before the target, and never that it was open (EXC-1284). Only such a
// database is removed without a copy when it can no longer be closed.
var ErrNeverOpened = errors.New("the restored database never opened")

// recoveryNotReachedLine is Postgres's verdict as its log writes it.
const recoveryNotReachedLine = "FATAL:  " + recoveryNotReachedMessage

// openedLines are what Postgres writes as it leaves recovery; any one of them means a login may have written.
// Being ready for read-only connections is not among them.
var openedLines = []string{"database system is ready to accept connections", "archive recovery complete", "selected new timeline"}

type containerOutputReader interface {
	ContainerOutput(ctx context.Context, id string) (string, error)
}

// neverOpened reports that containerID, built by this run, is proven never to have opened. It is stopped before
// the proof is read for good, so nothing can happen after it. Whatever cannot be read proves nothing.
func neverOpened(ctx context.Context, dc provisioner.DockerClient, containerID string) bool {
	reader, ok := dc.(containerOutputReader)
	if !ok || !saysNeverOpened(ctx, reader, containerID) {
		return false
	}
	if err := dc.StopContainer(ctx, containerID); err != nil {
		log.Printf("restore: stop the database that did not reach its target: %v", err)
		return false
	}
	return saysNeverOpened(ctx, reader, containerID)
}

func saysNeverOpened(ctx context.Context, reader containerOutputReader, containerID string) bool {
	said, err := reader.ContainerOutput(ctx, containerID)
	if err != nil {
		log.Printf("restore: %v", err)
		return false
	}
	opened := slices.ContainsFunc(openedLines, func(line string) bool { return strings.Contains(said, line) })
	return !opened && strings.Contains(said, recoveryNotReachedLine)
}
