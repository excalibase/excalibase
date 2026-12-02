package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// The document watcher of a DocumentDB project (EXC-929): the same chart as
// the row watcher, a second release beside it, reading the DocumentDB
// database in the watcher's documentdb mode. It publishes under the project's
// own subjects with the project's bus identity; the engine tells documents
// from rows by the database being served as one.

// documentWatcherReleaseName is the Helm release of the document watcher.
const documentWatcherReleaseName = "excalibase-watcher-documentdb"

// ErrDocumentWatcherImageUnset refuses a document watcher without its own
// pinned image: a watcher release that predates document mode ignores the
// mode and would publish the raw rows of DocumentDB's tables.
var ErrDocumentWatcherImageUnset = errors.New("DOCUMENTDB_WATCHER_IMAGE is not set; refusing to run a document watcher on an image that may not know document mode")

// SetDocumentDBRealtime decides whether new DocumentDB clusters are set up
// for realtime (the documentdbrealtime feature).
func (p *PostgreSQLProvisioner) SetDocumentDBRealtime(on bool) { p.documentDBRealtime = on }

// SetDocumentWatcherImage pins the image document watchers run.
func (p *PostgreSQLProvisioner) SetDocumentWatcherImage(reference string) {
	p.documentWatcherImage = reference
}

// DocumentWatcherImageSet refuses before any change when no document watcher
// image is pinned: the set-up could not finish.
func (p *PostgreSQLProvisioner) DocumentWatcherImageSet() error {
	if p.watcherChartPath != "" && p.documentWatcherImage == "" {
		return ErrDocumentWatcherImageUnset
	}
	return nil
}

// DeployDocumentWatcher installs or upgrades the project's document watcher.
// The caller has run the realtime SQL: the publication and the watcher's
// grants exist, and every collection table logs whole old rows.
func (p *PostgreSQLProvisioner) DeployDocumentWatcher(ctx context.Context, spec WatcherSpec) error {
	if p.watcherChartPath == "" {
		return nil
	}
	if p.documentWatcherImage == "" {
		return ErrDocumentWatcherImageUnset
	}
	repository, tag, err := splitImageReference(p.documentWatcherImage)
	if err != nil {
		return fmt.Errorf("DOCUMENTDB_WATCHER_IMAGE: %w", err)
	}
	if err := p.storeWatcherCertificate(ctx, spec); err != nil {
		return err
	}
	spec.DBName = config.DocumentDBDatabase
	values := watcherValues(spec, repository, tag)
	values["postgres"] = documentWatcherPostgres(values["postgres"].(map[string]interface{}))
	if err := p.client.ApplyHelmChart(ctx, spec.Namespace, documentWatcherReleaseName, p.watcherChartPath, values); err != nil {
		log.Printf("WARN: document watcher deployment failed for %s: %v", spec.ProjectID, err)
		return err
	}
	return nil
}

// documentWatcherPostgres is the row watcher's replication settings turned to
// document mode: its own slot, the provisioned publication, nothing created
// or read beyond the stream.
func documentWatcherPostgres(rows map[string]interface{}) map[string]interface{} {
	documents := make(map[string]interface{}, len(rows)+4)
	for key, value := range rows {
		documents[key] = value
	}
	documents["mode"] = documentWatcherMode
	documents["slotName"] = config.DocumentDBWatcherSlot
	documents["publicationName"] = config.DocumentDBWatcherPublication
	documents["createPublication"] = false
	documents["captureDdl"] = false
	documents["snapshotMode"] = "none"
	documents["namesBucket"] = config.DocumentDBWatcherNamesBucket
	return documents
}

// documentWatcherMode is the watcher's postgres.mode for a DocumentDB cluster.
const documentWatcherMode = "documentdb"

// StopDocumentWatcher removes the project's document watcher; none is fine.
func (p *PostgreSQLProvisioner) StopDocumentWatcher(ctx context.Context, namespace, _ string) error {
	return p.client.UninstallHelmChart(ctx, namespace, documentWatcherReleaseName)
}
