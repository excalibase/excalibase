package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/wakerapi"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

const (
	maxWakerBodyBytes = 64 << 10
	maxWakerPorts     = 4096
	// wakeBudget bounds one wake, cold start included; a waker that hung up
	// does not cut a wake short half way.
	wakeBudget = 100 * time.Second
	// wakerTokenHeader carries the waker's token as a bearer token.
	wakerTokenHeader = "Authorization"
	wakerTokenScheme = "Bearer "
)

// WakerAuthenticator names the server a waker token was issued on.
type WakerAuthenticator interface {
	WakerNode(ctx context.Context, token string) (string, error)
}

// WakerRouteReader is the route table the waker reads and reports to.
type WakerRouteReader interface {
	WakerRoutesOn(ctx context.Context, node string) ([]storage.WakerRoute, error)
	MarkWakerListening(ctx context.Context, node, address string, ports []int) error
}

// WakerWaker wakes the database on a server's port.
type WakerWaker interface {
	Wake(ctx context.Context, node string, port int) (string, error)
}

// WakerHandler serves the waker on every server (EXC-995). A waker reaches
// only its own server's ports: the server comes from its token, never from
// the request.
type WakerHandler struct {
	auth   WakerAuthenticator
	routes WakerRouteReader
	waker  WakerWaker
}

// NewWakerHandler returns the handler.
func NewWakerHandler(auth WakerAuthenticator, routes WakerRouteReader, waker WakerWaker) (*WakerHandler, error) {
	if auth == nil || routes == nil || waker == nil {
		return nil, errors.New("waker handler: needs the token check, the routes and the wake")
	}
	return &WakerHandler{auth: auth, routes: routes, waker: waker}, nil
}

type wakerNodeKey struct{}

// Mount serves the waker's routes behind gates, then its token.
func (h *WakerHandler) Mount(r chi.Router, gates ...func(http.Handler) http.Handler) {
	chain := append(append([]func(http.Handler) http.Handler{}, gates...), h.requireWaker)
	r.With(chain...).Post(wakerapi.RoutesPath, h.serveRoutes)
	r.With(chain...).Post(wakerapi.WakePath, h.serveWake)
}

func (h *WakerHandler) requireWaker(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, found := strings.CutPrefix(r.Header.Get(wakerTokenHeader), wakerTokenScheme)
		if !found || token == "" {
			httpError(w, errUnauthorized, http.StatusUnauthorized)
			return
		}
		// A waker that hung up still has its wake run to the end, so the check outlives it too.
		node, err := awaited(context.WithoutCancel(r.Context()), func(ctx context.Context) (string, error) {
			return h.auth.WakerNode(ctx, token)
		})
		if err != nil || node == "" {
			log.Printf("waker: refused a token: %v", err)
			overbreak.NothingRan(w)
			writeReadRefusal(w, err, http.StatusUnauthorized, errUnauthorized, k8s.ErrWakerTokenRefused)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), wakerNodeKey{}, node)))
	})
}

func (h *WakerHandler) serveRoutes(w http.ResponseWriter, r *http.Request) {
	node, _ := r.Context().Value(wakerNodeKey{}).(string)
	var asked wakerapi.RoutesRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWakerBodyBytes)).Decode(&asked); err != nil || !validPorts(asked.Listening) {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	// The waker's own pod address, as the connection shows it.
	address, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	if err := h.routes.MarkWakerListening(r.Context(), node, address, asked.Listening); err != nil {
		log.Printf("waker routes for %s: %v", logsafe.Value(node), err)
		httpError(w, "routes failed", http.StatusInternalServerError)
		return
	}
	routes, err := h.routes.WakerRoutesOn(r.Context(), node)
	if err != nil {
		log.Printf("waker routes for %s: %v", logsafe.Value(node), err)
		httpError(w, "routes failed", http.StatusInternalServerError)
		return
	}
	ports := make([]int, 0, len(routes))
	for _, route := range routes {
		ports = append(ports, route.Port)
	}
	writeJSONStatus(w, http.StatusOK, wakerapi.RoutesResponse{Ports: ports})
}

func (h *WakerHandler) serveWake(w http.ResponseWriter, r *http.Request) {
	node, _ := r.Context().Value(wakerNodeKey{}).(string)
	var asked wakerapi.WakeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWakerBodyBytes)).Decode(&asked); err != nil || !validPorts([]int{asked.Port}) {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), wakeBudget)
	defer cancel()
	address, err := h.waker.Wake(ctx, node, asked.Port)
	switch {
	case err == nil:
		writeJSONStatus(w, http.StatusOK, wakerapi.WakeResponse{Address: address})
	case errors.Is(err, warmpool.ErrWakeWait):
		writeJSONStatus(w, http.StatusServiceUnavailable, wakerapi.WakeResponse{Error: "wait"})
	case errors.Is(err, storage.ErrNoWakerRoute):
		writeJSONStatus(w, http.StatusNotFound, wakerapi.WakeResponse{Error: "no database sleeps on this port"})
	default:
		log.Printf("ERROR: waker: wake port %d on %s: %v", asked.Port, logsafe.Value(node), err)
		writeJSONStatus(w, http.StatusBadGateway, wakerapi.WakeResponse{Error: "wake failed"})
	}
}

func validPorts(ports []int) bool {
	if len(ports) > maxWakerPorts {
		return false
	}
	for _, port := range ports {
		if port < 1 || port > 65535 {
			return false
		}
	}
	return true
}
