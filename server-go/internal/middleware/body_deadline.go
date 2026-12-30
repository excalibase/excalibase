package middleware

import (
	"io"
	"net/http"
	"regexp"
	"time"
)

// BodyDeadline gives the client limit, from the start of the request, to send its whole body. A
// client that sends a few bytes and stalls otherwise holds a goroutine and a connection for as long as it
// cares to stay. A server-wide ReadTimeout is not used because it is not lifted when the body is in:
// it would end log follows, MCP and other streams, so the routes in longRoutes are left alone too.
// A long route whose body BoundBody reads ahead keeps the deadline: nothing of it runs before the body is in.
// The deadline is lifted again when the body ends, so what the handler does after is not bound by it.
func BodyDeadline(limit time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body == nil || r.Body == http.NoBody || isLongRoute(r.Method, r.URL.Path) && !smallBodyOnLongRoute(r.URL.Path) && !readAhead(r.Method, r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			control := http.NewResponseController(w)
			if err := control.SetReadDeadline(time.Now().Add(limit)); err == nil {
				r.Body = &deadlineBody{ReadCloser: r.Body, lift: func() { _ = control.SetReadDeadline(time.Time{}) }}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// deadlineBody lifts the connection's read deadline when its body reaches the end.
type deadlineBody struct {
	io.ReadCloser
	lift func()
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.lift()
	}
	return n, err
}

// smallBodyPaths are long routes that wait or stream in their answer, but whose request body is
// small: a few choices, or a function call's one megabyte. They keep the body deadline, which
// lifts at the end of the body anyway.
var smallBodyPaths = regexp.MustCompile(`^(/api/provision/` + seg + `/snapshot/export|/functions/v1/.*)$`)

func smallBodyOnLongRoute(path string) bool {
	return smallBodyPaths.MatchString(path)
}
