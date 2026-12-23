package handler

import (
	"log"
	"net/http"
)

// errTokenRefused is all a caller is told about a token that does not verify:
// the library's reason names what it expected (EXC-1209). The log keeps it.
const errTokenRefused = "the access token is not valid"

func refuseToken(w http.ResponseWriter, projectID string, err error) {
	log.Printf("access token refused for %s: %s", safeLog(projectID), safeLog(err.Error()))
	httpError(w, errTokenRefused, http.StatusUnauthorized)
}
