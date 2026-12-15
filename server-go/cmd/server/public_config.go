package main

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// publicConfigFields is what the sign-in, sign-up and account-deletion pages read
// before there is a session; everything else is for signed-in callers.
var publicConfigFields = []string{"deploymentMode", "credits", "supportEmail"}

// publicConfigFeatures are the flags those pages gate on: the account-deletion pages, and the layout the sign-in
// page is drawn in.
var publicConfigFeatures = []string{"accountdelete", "studio_v2"}

// configForCaller serves the full config to a signed-in caller and the narrow one to anyone else.
func configForCaller(full http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if auth.GetUser(r.Context()) != nil {
			full(w, r)
			return
		}
		recorder := httptest.NewRecorder()
		full(recorder, r)
		var all map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &all); err != nil {
			log.Printf("narrow /api/config: %v", err)
			http.Error(w, "config unavailable", http.StatusInternalServerError)
			return
		}
		narrow := map[string]any{}
		for _, key := range publicConfigFields {
			if v, ok := all[key]; ok {
				narrow[key] = v
			}
		}
		narrow["features"] = narrowFeatures(all["features"])
		w.Header().Set(contentTypeHeader, jsonContentType)
		if err := json.NewEncoder(w).Encode(narrow); err != nil {
			log.Printf("write /api/config: %v", err)
		}
	}
}

func narrowFeatures(raw json.RawMessage) map[string]bool {
	var all map[string]bool
	_ = json.Unmarshal(raw, &all)
	out := map[string]bool{}
	for _, name := range publicConfigFeatures {
		if v, ok := all[name]; ok {
			out[name] = v
		}
	}
	return out
}
