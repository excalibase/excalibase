package provisioner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// The gateway container of a DocumentDB project on one host (EXC-576). It is
// stateless: what it serves lives in the database container, and what it
// presents is a certificate written into it before it starts.

const (
	documentDBGatewayHome   = "/home/documentdb/gateway"
	documentDBGatewayTLSDir = documentDBGatewayHome + "/tls"
	// DocumentDBGatewayCAPath is the CA a Mongo client verifies the gateway with.
	DocumentDBGatewayCAPath   = documentDBGatewayTLSDir + "/ca.crt"
	documentDBGatewayReadyGap = 200 * time.Millisecond
)

// documentDBGatewayReady bounds the wait for a started gateway to listen; it
// first waits for Postgres itself.
var documentDBGatewayReady = 2 * time.Minute

// documentDBGatewayOwner is the pinned gateway image's user.
var documentDBGatewayOwner = FileOwner{UID: 1000, GID: 1000}

// ErrDocumentDBGatewayNotReady is a gateway that did not start listening.
var ErrDocumentDBGatewayNotReady = errors.New("the DocumentDB gateway did not start listening")

// DocumentDBLimits splits a tier between the database and its gateway: the
// gateway takes a quarter of the memory and CPU, the database the rest, so the
// project as a whole never exceeds its tier.
func DocumentDBLimits(tier ContainerLimits) (database, gateway ContainerLimits) {
	gateway = ContainerLimits{MemoryBytes: tier.MemoryBytes / 4, NanoCPUs: tier.NanoCPUs / 4}
	database = ContainerLimits{MemoryBytes: tier.MemoryBytes - gateway.MemoryBytes, NanoCPUs: tier.NanoCPUs - gateway.NanoCPUs}
	return database, gateway
}

// StartDocumentDBGateway creates the project's gateway in the database
// container's network namespace, with a certificate for the names a client
// dials, starts it and waits until it listens. A gateway left over from an
// earlier attempt is replaced.
func StartDocumentDBGateway(ctx context.Context, docker DockerClient, projectID, databaseContainer string, limits ContainerLimits) error {
	material, err := newGatewayTLS(DatabaseContainerName(projectID), time.Now())
	if err != nil {
		return err
	}
	return StartDocumentDBGatewayWithTLS(ctx, docker, projectID, databaseContainer, limits, GatewayTLS{material})
}

// GatewayTLS is the certificate material a gateway presents.
type GatewayTLS struct{ material gatewayTLS }

// StartDocumentDBGatewayWithTLS is StartDocumentDBGateway presenting kept
// material, so a rebuilt project's clients keep the CA they saved (EXC-594).
func StartDocumentDBGatewayWithTLS(ctx context.Context, docker DockerClient, projectID, databaseContainer string, limits ContainerLimits, kept GatewayTLS) error {
	id, err := launchDocumentDBGateway(ctx, docker, projectID, databaseContainer, limits, kept)
	if err != nil {
		return err
	}
	return waitForGateway(ctx, docker, id)
}

// StartShutDocumentDBGateway starts the gateway of a database still shut to the network (EXC-1293), which does
// not listen until that opens: RestartDocumentDBGateway then. A nil kept takes a new certificate.
func StartShutDocumentDBGateway(ctx context.Context, docker DockerClient, projectID, databaseContainer string, limits ContainerLimits, kept *GatewayTLS) error {
	if kept == nil {
		material, err := newGatewayTLS(DatabaseContainerName(projectID), time.Now())
		if err != nil {
			return err
		}
		kept = &GatewayTLS{material}
	}
	_, err := launchDocumentDBGateway(ctx, docker, projectID, databaseContainer, limits, *kept)
	return err
}

// launchDocumentDBGateway creates and starts the gateway container and answers its id.
func launchDocumentDBGateway(ctx context.Context, docker DockerClient, projectID, databaseContainer string, limits ContainerLimits, kept GatewayTLS) (string, error) {
	name := DocumentDBGatewayName(projectID)
	if err := docker.RemoveContainer(ctx, name); err != nil {
		return "", fmt.Errorf("remove earlier gateway: %w", err)
	}
	material := kept.material
	id, err := docker.CreateContainerSpec(ctx, ContainerSpec{
		Name:  name,
		Image: config.DocumentDBGatewayImage(),
		Cmd: []string{"--create-user", "false", "--pg-port", "5432",
			"--cert-path", documentDBGatewayTLSDir + "/tls.crt", "--key-file", documentDBGatewayTLSDir + "/tls.key"},
		Limits:     limits,
		StopSignal: documentDBStopSignal,
		NetnsOf:    databaseContainer,
	})
	if err != nil {
		return "", fmt.Errorf("create gateway: %w", err)
	}
	archive, err := material.tarball("tls", documentDBGatewayOwner)
	if err != nil {
		return "", err
	}
	if err := docker.CopyToContainer(ctx, id, documentDBGatewayHome, archive); err != nil {
		return "", fmt.Errorf("write gateway certificate: %w", err)
	}
	if err := docker.StartContainer(ctx, id); err != nil {
		return "", fmt.Errorf("start gateway: %w", err)
	}
	return id, nil
}

// waitForGateway probes the gateway's port from inside its own namespace.
func waitForGateway(ctx context.Context, docker DockerClient, gateway string) error {
	probe := []string{"bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/" + strconv.Itoa(config.DocumentDBGatewayPort)}
	deadline := time.Now().Add(documentDBGatewayReady)
	for time.Now().Before(deadline) {
		if code, err := docker.ExecInContainer(ctx, gateway, probe); err == nil && code == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(documentDBGatewayReadyGap):
		}
	}
	return fmt.Errorf("%w within %s", ErrDocumentDBGatewayNotReady, documentDBGatewayReady)
}

// RestartDocumentDBGateway restarts the gateway in the database's current
// network namespace. A database container that restarts gets a new one, and
// a gateway still holding the old serves nothing.
func RestartDocumentDBGateway(ctx context.Context, docker DockerClient, projectID string) error {
	name := DocumentDBGatewayName(projectID)
	if err := docker.StopContainer(ctx, name); err != nil {
		return err
	}
	if err := docker.StartContainer(ctx, name); err != nil {
		return err
	}
	return waitForGateway(ctx, docker, name)
}

// DocumentDBGatewayStale reports a running database whose gateway is not
// running or started before it, so holds a namespace that is gone.
func DocumentDBGatewayStale(ctx context.Context, docker DockerClient, projectID, databaseContainer string) (bool, error) {
	database, err := docker.ContainerState(ctx, databaseContainer)
	if err != nil || !database.Running {
		return false, err
	}
	gateway, err := docker.ContainerState(ctx, DocumentDBGatewayName(projectID))
	if err != nil {
		return false, err
	}
	if !gateway.Found {
		return false, fmt.Errorf("project %s has no DocumentDB gateway container", projectID)
	}
	return !gateway.Running || gateway.StartedAt.Before(database.StartedAt), nil
}

// DocumentDBGatewayCA reads the CA the project's gateway certificate is
// signed by, from the gateway itself.
func DocumentDBGatewayCA(ctx context.Context, docker DockerClient, projectID string) ([]byte, error) {
	return readGatewayFile(ctx, docker, projectID, tlsCAFile)
}

// ReadDocumentDBGatewayTLS reads what the project's gateway presents; found
// is false when it has no gateway.
func ReadDocumentDBGatewayTLS(ctx context.Context, docker DockerClient, projectID string) (GatewayTLS, bool, error) {
	state, err := docker.ContainerState(ctx, DocumentDBGatewayName(projectID))
	if err != nil || !state.Found {
		return GatewayTLS{}, false, err
	}
	var files [3][]byte
	for i, name := range []string{tlsCAFile, tlsCertFile, tlsKeyFile} {
		if files[i], err = readGatewayFile(ctx, docker, projectID, name); err != nil {
			return GatewayTLS{}, false, err
		}
	}
	return GatewayTLS{gatewayTLS{caPEM: files[0], certPEM: files[1], keyPEM: files[2]}}, true, nil
}

// readGatewayFile reads one file of the gateway's tls directory.
func readGatewayFile(ctx context.Context, docker DockerClient, projectID, file string) ([]byte, error) {
	body, err := readContainerFile(ctx, docker, DocumentDBGatewayName(projectID), documentDBGatewayTLSDir+"/"+file)
	if err != nil {
		return nil, fmt.Errorf("read the gateway %s of %s: %w", file, projectID, err)
	}
	return body, nil
}

// readContainerFile reads one small file out of a container.
func readContainerFile(ctx context.Context, docker DockerClient, container, filePath string) ([]byte, error) {
	file := path.Base(filePath)
	stream, err := docker.CopyFromContainer(ctx, container, filePath)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	reader := tar.NewReader(stream)
	for {
		header, err := reader.Next()
		if err != nil {
			return nil, err
		}
		if header.Typeflag != tar.TypeReg || path.Base(header.Name) != file {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(reader, 64<<10))
		if err != nil || len(body) == 0 {
			return nil, fmt.Errorf("%s is empty or unreadable: %v", file, err)
		}
		return body, nil
	}
}

// tarball packs the material as directory dir, readable by owner only.
func (m gatewayTLS) tarball(dir string, owner FileOwner) (io.Reader, error) {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	if err := writer.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o700, Uid: owner.UID, Gid: owner.GID, ModTime: time.Now()}); err != nil {
		return nil, err
	}
	for _, file := range []struct {
		name string
		body []byte
	}{{tlsCAFile, m.caPEM}, {tlsCertFile, m.certPEM}, {tlsKeyFile, m.keyPEM}} {
		header := &tar.Header{Name: dir + "/" + file.name, Mode: 0o600, Size: int64(len(file.body)), Uid: owner.UID, Gid: owner.GID, ModTime: time.Now()}
		if err := writer.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := writer.Write(file.body); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return &buffer, nil
}
