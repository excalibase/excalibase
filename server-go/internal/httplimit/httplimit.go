// Package httplimit is what every HTTP listener of the platform allows a
// request's headers. They are read before anybody is identified, so what one
// unfinished request can hold, and for how long, is what a stranger can
// (EXC-1449). Bodies are not limited here.
package httplimit

import "time"

const (
	// HeaderBytes is for http.Server.MaxHeaderBytes: well above a browser's
	// cookies and tokens, which a customer's own function receives too.
	HeaderBytes = 64 << 10
	// HeaderTime is for http.Server.ReadHeaderTimeout.
	HeaderTime = 10 * time.Second
)
