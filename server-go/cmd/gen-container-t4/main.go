// Command gen-container-t4 writes migration 000140, the container column and
// T4 trigger of every container-level table (EXC-764 R1, P1b). Run it from
// server-go; a test fails when the committed files differ from its output.
package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const migrationsDir = "internal/storage/postgres/migrations"

func main() {
	files := map[string]string{
		"000140_container_tables.up.sql":   postgres.GenerateContainerTablesUp(),
		"000140_container_tables.down.sql": postgres.GenerateContainerTablesDown(),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(migrationsDir, name), []byte(body), 0o644); err != nil {
			log.Fatalf("write %s: %v", name, err)
		}
	}
}
