package provisioner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
)

const (
	outputTailLines = 2000
	maxOutputRead   = 8 << 20
)

// ContainerOutput is the end of what a container has written to stdout and stderr, across its restarts. One too
// long to read whole is an error: its newest lines would be the ones left out.
func (r *RealDockerClient) ContainerOutput(ctx context.Context, id string) (string, error) {
	stream, err := r.c.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(outputTailLines)})
	if err != nil {
		return "", fmt.Errorf("read the output of %s: %w", id, err)
	}
	defer stream.Close()
	limited := &io.LimitedReader{R: stream, N: maxOutputRead}
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, limited); err != nil {
		return "", fmt.Errorf("read the output of %s: %w", id, err)
	}
	if limited.N == 0 {
		return "", fmt.Errorf("read the output of %s: more than %d bytes", id, maxOutputRead)
	}
	return out.String(), nil
}
