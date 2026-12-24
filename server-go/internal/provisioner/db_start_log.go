package provisioner

import (
	"context"
	"fmt"
	"io"

	"github.com/docker/docker/api/types/container"
)

// logMarkLimit bounds what one look at a log's end reads.
const logMarkLimit = 4 << 10

// LogMark is the container's last log line with its time, which changes whenever it writes. See AwaitStart.
func (r *RealDockerClient) LogMark(ctx context.Context, id string) (string, error) {
	stream, err := r.c.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true, Tail: "1"})
	if err != nil {
		return "", fmt.Errorf("read the log of %s: %w", id, err)
	}
	defer stream.Close()
	last, err := io.ReadAll(io.LimitReader(stream, logMarkLimit))
	if err != nil {
		return "", fmt.Errorf("read the log of %s: %w", id, err)
	}
	return string(last), nil
}

var _ logMarker = (*RealDockerClient)(nil)
