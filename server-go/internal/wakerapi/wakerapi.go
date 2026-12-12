// Package wakerapi is what the waker and the control plane say to each other
// (EXC-995). The waker runs on every server; its calls carry its service
// account token, bound to Audience, which names the server it runs on.
package wakerapi

const (
	// RoutesPath: the waker reports the ports it listens on and is told the
	// ports routed to it.
	RoutesPath = "/internal/waker/routes"
	// WakePath: the waker asks for the database on a port to be woken.
	WakePath = "/internal/waker/wake"
	// Audience is the audience of the waker's projected token.
	Audience = "excalibase-waker"
)

// RoutesRequest is the ports the waker listens on.
type RoutesRequest struct {
	Listening []int `json:"listening"`
}

// RoutesResponse is the ports routed to the waker's server.
type RoutesResponse struct {
	Ports []int `json:"ports"`
}

// WakeRequest names the port a client arrived on.
type WakeRequest struct {
	Port int `json:"port"`
}

// WakeResponse is where the woken database answers. A 503 answer means wait
// and ask again; a 404 means no database sleeps on the port any more.
type WakeResponse struct {
	Address string `json:"address,omitempty"`
	Error   string `json:"error,omitempty"`
}
