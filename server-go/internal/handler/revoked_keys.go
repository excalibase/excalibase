package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
)

const hdrIfNoneMatch = "If-None-Match"

// RevokedKeys answers the engine's read of the revoked list (EXC-1221). The
// answer carries a version, so a reread of an unchanged list is empty.
func RevokedKeys(list *revokedkeys.List) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := list.Read(r.Context())
		if err != nil {
			log.Printf("ERROR: read the revoked key list: %v", err)
			httpError(w, "the revoked key list cannot be read", http.StatusServiceUnavailable)
			return
		}
		body, err := json.Marshal(map[string]any{"keys": rows})
		if err != nil {
			httpError(w, "the revoked key list cannot be read", http.StatusInternalServerError)
			return
		}
		sum := sha256.Sum256(body)
		version := `"` + hex.EncodeToString(sum[:]) + `"`
		w.Header().Set("ETag", version)
		if r.Header.Get(hdrIfNoneMatch) == version {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set(hdrContentType, mimeJSON)
		_, _ = w.Write(body)
	}
}
