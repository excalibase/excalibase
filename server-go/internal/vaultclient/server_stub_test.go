package vaultclient

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

// serveVault answers the routes HTTPClient calls, over a real vault.
func serveVault(r chi.Router, v *vault.Vault, tokens []string) {
	r.Get("/status", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]bool{"initialized": v.Initialized(), "sealed": v.Sealed()}, nil)
	})
	r.Get("/pki/public-key", func(w http.ResponseWriter, _ *http.Request) {
		pem, err := v.GetPublicKey()
		answer(w, map[string]string{"key": pem, "algorithm": "EC-P256"}, err)
	})
	r.Group(func(r chi.Router) {
		r.Use(requireToken(tokens))
		r.Get("/secrets-list", func(w http.ResponseWriter, req *http.Request) {
			paths, err := v.List(req.URL.Query().Get("prefix"))
			if paths == nil {
				paths = []string{}
			}
			answer(w, map[string][]string{"paths": paths}, err)
		})
		r.Delete("/secrets-list", func(w http.ResponseWriter, req *http.Request) {
			deleted, err := v.DeletePrefix(req.URL.Query().Get("prefix"))
			answer(w, map[string]int{"deleted": deleted}, err)
		})
		r.Get("/secrets/*", func(w http.ResponseWriter, req *http.Request) {
			data, err := v.Get(chi.URLParam(req, "*"))
			answer(w, data, err)
		})
		r.Put("/secrets/*", putSecret(v))
		r.Delete("/secrets/*", func(w http.ResponseWriter, req *http.Request) {
			answer(w, map[string]string{"status": "ok"}, v.Delete(chi.URLParam(req, "*")))
		})
	})
}

func putSecret(v *vault.Vault) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var data map[string]string
		if err := json.NewDecoder(req.Body).Decode(&data); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		path, written, err := chi.URLParam(req, "*"), true, error(nil)
		if req.Header.Get("If-None-Match") == "*" {
			written, err = v.PutIfAbsent(path, data)
		} else {
			err = v.Put(path, data)
		}
		if err == nil && !written {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		answer(w, map[string]string{"status": "ok"}, err)
	}
}

func requireToken(tokens []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			got, bearer := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
			for _, token := range tokens {
				if bearer && got == token {
					next.ServeHTTP(w, req)
					return
				}
			}
			w.WriteHeader(http.StatusUnauthorized)
		})
	}
}

func answer(w http.ResponseWriter, body any, err error) {
	switch {
	case errors.Is(err, vault.ErrSealed):
		w.WriteHeader(http.StatusServiceUnavailable)
	case errors.Is(err, vault.ErrNotFound):
		w.WriteHeader(http.StatusNotFound)
	case err != nil:
		w.WriteHeader(http.StatusInternalServerError)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
}
