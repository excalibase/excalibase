package service

import (
	"context"
	"io"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// containerTar streams what script, a tar command, writes in the container, as the engine's archive call would.
// That call holds the container's lock until its last byte is read, so every other call on the container waited
// for our upload to the backup store (EXC-1232); an exec holds none.
//
// The stream ends with the command's own error, after tar's closing blocks: a caller reads it to its end
// (drainTar) and not only to the last entry. A file cut short is an error to tar's reader, never a whole file.
func containerTar(ctx context.Context, streamer ContainerStreamer, container, script string) io.ReadCloser {
	reader, writer := io.Pipe()
	go func() {
		writer.CloseWithError(streamer.StreamExec(ctx, container, []string{"bash", "-c", script}, writer))
	}()
	// The engine's stream does not end with the context by itself. A context already over at the start is the
	// streamer's to report: the engine refuses the exec, and nothing is left to wait for.
	stop := func() bool { return false }
	if ctx.Err() == nil {
		stop = context.AfterFunc(ctx, func() { _ = writer.CloseWithError(ctx.Err()) })
	}
	return &tarStream{PipeReader: reader, stop: stop}
}

type tarStream struct {
	*io.PipeReader
	stop func() bool
}

func (s *tarStream) Close() error {
	s.stop()
	return s.PipeReader.Close()
}

// containerFiles streams the files to ship as a tar: by exec (containerTar), or, from a container that takes no
// exec (stopped, crashed, paused), by the engine's archive call of copyPath. Its lock delays nothing that
// matters there, and without it the last closed files would wait until the database runs again.
func containerFiles(ctx context.Context, docker provisioner.DockerClient, streamer ContainerStreamer,
	container, copyPath, script string) (io.ReadCloser, error) {
	// A state the engine cannot tell is read as running: the exec then answers for it, and holds no lock.
	state, err := docker.ContainerState(ctx, container)
	if err == nil && state.Found && (!state.Running || state.NoExec) {
		return docker.CopyFromContainer(ctx, container, copyPath)
	}
	return containerTar(ctx, streamer, container, script), nil
}

// drainTar reads past the archive's end and answers how the command ended.
func drainTar(stream io.Reader) error {
	_, err := io.Copy(io.Discard, stream)
	return err
}
