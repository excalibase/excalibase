package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// hangingUpload starts an import for projectID whose file never finishes arriving, and returns once
// the server is reading it. The returned func drops the upload and waits for the answer.
func hangingUpload(t *testing.T, f *importFixture, projectID string) func() {
	t.Helper()
	body, client := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "/api/schema/"+projectID+"/import", body)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := f.do(req)
		_ = body.Close()
		done <- rec
	}()
	// A pipe write returns only once it has been read.
	_, err := client.Write([]byte("--x\r\n"))
	if err != nil {
		rec := <-done
		t.Fatalf("%s was refused: %d %s", projectID, rec.Code, rec.Body)
	}
	return func() {
		_ = client.CloseWithError(io.ErrUnexpectedEOF)
		<-done
	}
}

// EXC-1255: an upload that is still arriving holds no import slot, so slow uploads of two projects
// do not stop a third one's import.
func TestSlowUploadsDoNotHoldTheImportSlots(t *testing.T) {
	f := newImportFixture(t)
	for i := range importSlots {
		defer hangingUpload(t, f, "proj_slow"+strconv.Itoa(i))()
	}

	rec := f.do(multipartRequest(t, importPath(), formPart{"options", "", validImportOptions}, formPart{"file", "a.csv", "Name,Age\na,1\n"}))

	if rec.Code != http.StatusCreated {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
}

// Uploads on their way in are bounded too: each is a file on the replica's disk.
func TestUploadsArrivingAtOnceAreBounded(t *testing.T) {
	f := newImportFixture(t)
	for i := range uploadSlots {
		defer hangingUpload(t, f, "proj_slow"+strconv.Itoa(i))()
	}

	rec := f.do(multipartRequest(t, importPath(), formPart{"options", "", validImportOptions}, formPart{"file", "a.csv", "Name,Age\na,1\n"}))

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
}
