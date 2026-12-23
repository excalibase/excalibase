package handler

import (
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

// writeIndexError answers a refused index create. The two refusals a customer meets most are said with the names
// they sent (EXC-1069); every other error is a schema error.
func writeIndexError(w http.ResponseWriter, err error, req schema.CreateIndexRequest) {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch pqErr.Code {
		case "42P07":
			log.Printf("create index refused: %v", err)
			httpError(w, fmt.Sprintf("an index or table named %q already exists; choose another name", req.Name), http.StatusConflict)
			return
		case "42P01":
			log.Printf("create index refused: %v", err)
			table := req.Table
			if req.Schema != "" {
				table = req.Schema + "." + table
			}
			httpError(w, fmt.Sprintf("the table %q does not exist", table), http.StatusBadRequest)
			return
		}
	}
	schemaError(w, err, http.StatusInternalServerError)
}
