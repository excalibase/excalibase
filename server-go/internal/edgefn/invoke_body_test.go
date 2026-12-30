package edgefn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

type received struct {
	body     []byte
	declared int64
	chunked  bool
}

func recordingRuntime(t *testing.T, into *received) *RuntimeClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		into.declared, into.chunked = r.ContentLength, len(r.TransferEncoding) > 0
		into.body, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"status":200}`)
	}))
	t.Cleanup(srv.Close)
	return NewRuntimeClient(srv.URL, "")
}

// documentBodies are bodies that escaping and cutting into pieces could get wrong.
func documentBodies() map[string]string {
	random := make([]byte, 100<<10)
	source := rand.NewChaCha8([32]byte{})
	_, _ = source.Read(random)
	bodies := map[string]string{
		"empty":        "",
		"zero bytes":   strings.Repeat("\x00", 9000),
		"binary":       string(random),
		"broken UTF-8": "a\xffb\xc3" + strings.Repeat("\x80", 9000) + "\xe2\x82",
		"quotes":       `"}<script>&\` + "\n\t\r\b\f\u2028\u2029",
		"1 MiB":        strings.Repeat("abc€𝄞", 1<<20/10),
	}
	// A character of several bytes at every place around where a long body is cut.
	for _, character := range []string{"é", "€", "𝄞"} {
		for before := 4090; before <= 4100; before++ {
			bodies[character+strings.Repeat("-", before-4089)] = strings.Repeat("x", before) + strings.Repeat(character, 3000)
		}
	}
	return bodies
}

// The runtime gets, byte for byte, the JSON document of the whole request.
func TestInvokeSendsTheRequestAsOneDocument(t *testing.T) {
	var got received
	client := recordingRuntime(t, &got)
	for name, body := range documentBodies() {
		for _, headers := range []map[string]string{nil, {"X-Body": `"body":""`, "A": "<>"}} {
			sent := InvokeRequest{Method: http.MethodPost, URL: `/functions/v1/p/f?q="}`, Headers: headers, Body: body}
			if _, err := client.Invoke(context.Background(), "p--f", sent); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want, err := json.Marshal(sent)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.body, want) || got.declared != int64(len(want)) || got.chunked {
				t.Errorf("%s: %d bytes (declared %d, chunked %t), want %d", name, len(got.body), got.declared, got.chunked, len(want))
			}
		}
	}
}

// While a call is with the runtime, the request's own body is the only copy of it
// held: no second one, let alone one grown by escaping.
func TestInvokeHoldsNoCopyOfTheBody(t *testing.T) {
	var held int64
	var before runtime.MemStats
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		var during runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&during)
		held = int64(during.HeapAlloc) - int64(before.HeapAlloc)
		_, _ = io.WriteString(w, `{"status":200}`)
	}))
	defer srv.Close()
	request := InvokeRequest{Method: http.MethodPost, Body: strings.Repeat("\x00", 1<<20)}
	runtime.GC()
	runtime.ReadMemStats(&before)
	if _, err := NewRuntimeClient(srv.URL, "").Invoke(context.Background(), "p--f", request); err != nil {
		t.Fatal(err)
	}
	if held > 1<<20 {
		t.Errorf("%d bytes more were held while the runtime had a 1 MiB body", held)
	}
}

// A runtime that is not there is an error that says so.
func TestInvokeOfARuntimeThatIsNotThere(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	client := NewRuntimeClient(srv.URL, "")
	client.SetRetryBudget(0)
	_, err := client.Invoke(context.Background(), "p--f", InvokeRequest{Body: "x"})
	if !errors.Is(err, ErrRuntimeUnreachable) {
		t.Errorf("%v", err)
	}
}

// A runtime that answers before it has read is an error, not a call that hangs.
func TestInvokeOfARuntimeThatDropsTheBodyHalfway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = r.Body.Read(make([]byte, 100))
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	_, err := NewRuntimeClient(srv.URL, "").Invoke(context.Background(), "p--f", InvokeRequest{Body: strings.Repeat("\x00", 1<<20)})
	if !errors.Is(err, ErrRuntimeTransport) {
		t.Errorf("%v", err)
	}
}
