package edgefn

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"
)

// requestBody is what a call sends: its length, and a reader of it for each try.
type requestBody struct {
	length int64
	open   func() io.Reader
}

func wholeBody(b []byte) requestBody {
	return requestBody{length: int64(len(b)), open: func() io.Reader { return bytes.NewReader(b) }}
}

// invokePiece is how much of a body is escaped at a time.
const invokePiece = 4 << 10

// invokeBody is json.Marshal(request), written from the request's one copy of
// its body instead of being built in memory: escaped, a body can be six times as
// long. Body is the last field, so the document ends with it.
func invokeBody(request InvokeRequest) (requestBody, error) {
	text := request.Body
	request.Body = ""
	document, err := json.Marshal(request)
	if err != nil {
		return requestBody{}, err
	}
	head := document[:len(document)-len(`"}`)]
	open := func() *invokeReader {
		r := &invokeReader{next: head, rest: text}
		r.encoder = json.NewEncoder(&r.escaped)
		return r
	}
	length, err := io.Copy(io.Discard, open())
	if err != nil {
		return requestBody{}, err
	}
	return requestBody{length: length, open: func() io.Reader { return open() }}, nil
}

type invokeReader struct {
	next    []byte // ready to be read
	rest    string // of the body, not yet escaped
	ended   bool   // the closing of the document is in next, or has been
	escaped bytes.Buffer
	encoder *json.Encoder
}

func (r *invokeReader) Read(p []byte) (int, error) {
	if len(r.next) == 0 {
		if err := r.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.next)
	r.next = r.next[n:]
	return n, nil
}

func (r *invokeReader) fill() error {
	switch {
	case r.rest != "":
		cut := pieceEnd(r.rest)
		r.escaped.Reset()
		if err := r.encoder.Encode(r.rest[:cut]); err != nil {
			return err
		}
		r.rest = r.rest[cut:]
		quoted := r.escaped.Bytes() // "...", and a newline
		r.next = quoted[1 : len(quoted)-2]
	case !r.ended:
		r.ended = true
		r.next = []byte(`"}`)
	default:
		return io.EOF
	}
	return nil
}

// pieceEnd is where to cut s so that no character is split. One that is not
// there to split, in bytes that are no text, is escaped byte by byte anyway.
func pieceEnd(s string) int {
	if len(s) <= invokePiece {
		return len(s)
	}
	for cut := invokePiece; cut > invokePiece-utf8.UTFMax; cut-- {
		if utf8.RuneStart(s[cut]) {
			return cut
		}
	}
	return invokePiece
}
