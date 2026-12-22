package s3gateway

import (
	"encoding/xml"
	"net/http"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/s3op"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

// maxCompleteBody bounds a CompleteMultipartUpload body: 10000 parts with room.
const maxCompleteBody = 4 << 20

func (s *Server) multipart(w http.ResponseWriter, r *http.Request, c caller, request s3op.Request) {
	upload := wire.MultipartUpload{AccessKeyID: c.keyID, Grant: c.grant, Bucket: request.Bucket, Key: request.Key, UploadID: c.query.Get("uploadId")}
	switch request.Kind {
	case s3op.CreateMultipart:
		s.createMultipart(w, r, c, request)
	case s3op.UploadPart:
		s.uploadPart(w, r, c, upload)
	case s3op.CompleteMultipart:
		s.completeMultipart(w, r, c, upload)
	case s3op.AbortMultipart:
		if err := s.cfg.Control.AbortMultipart(r.Context(), upload); err != nil {
			writeError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		s.listParts(w, r, c, upload)
	}
}

type initiateResult struct {
	XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
	Xmlns    string   `xml:"xmlns,attr"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	UploadID string   `xml:"UploadId"`
}

func (s *Server) createMultipart(w http.ResponseWriter, r *http.Request, c caller, request s3op.Request) {
	if err := refuseUnsupportedPut(r); err != nil {
		writeError(w, r, err)
		return
	}
	// The same reading and limits as a put's; the control plane seals the metadata into the upload id, so it reaches
	// CompleteMultipartUpload and is stored with the joined object.
	metadata, err := userMetadata(c.auth, r.Header)
	if err != nil {
		writeError(w, r, err)
		return
	}
	reply, err := s.cfg.Control.CreateMultipart(r.Context(), wire.MultipartCreateRequest{
		AccessKeyID: c.keyID, Grant: c.grant, Bucket: request.Bucket, Key: request.Key, ContentType: r.Header.Get(headerContentType), Metadata: metadata,
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeXML(w, http.StatusOK, initiateResult{Xmlns: s3Namespace, Bucket: request.Bucket, Key: request.Key, UploadID: reply.UploadID})
}

func partNumber(raw string) (int32, error) {
	number, err := strconv.Atoi(raw)
	if err != nil || number < 1 || number > 10000 {
		return 0, &sigv4.Error{Status: http.StatusBadRequest, Code: codeInvalidArg, Message: "part number must be from 1 to 10000"}
	}
	return int32(number), nil
}

// uploadPart stages one part like a put: the body is read through the
// signature's checks with its last byte held back, so the store only ever
// completes a part that verified, and a part is never confirmed on its own.
func (s *Server) uploadPart(w http.ResponseWriter, r *http.Request, c caller, upload wire.MultipartUpload) {
	if r.Header.Get("X-Amz-Copy-Source") != "" {
		writeError(w, r, notImplemented("copying a part is not supported"))
		return
	}
	number, err := partNumber(c.query.Get("partNumber"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	body, err := c.auth.Body(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	link, err := s.cfg.Control.PartLink(r.Context(), wire.MultipartPartRequest{MultipartUpload: upload, PartNumber: number, Size: body.Length()})
	if err != nil {
		writeError(w, r, err)
		return
	}
	etag, err := s.stage(r.Context(), w, link.URL, link.Headers, body)
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
}

type completeBody struct {
	XMLName xml.Name `xml:"CompleteMultipartUpload"`
	Parts   []struct {
		PartNumber int32  `xml:"PartNumber"`
		ETag       string `xml:"ETag"`
	} `xml:"Part"`
}

type completeResult struct {
	XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
	Xmlns   string   `xml:"xmlns,attr"`
	Bucket  string   `xml:"Bucket"`
	Key     string   `xml:"Key"`
	ETag    string   `xml:"ETag"`
}

func (s *Server) completeMultipart(w http.ResponseWriter, r *http.Request, c caller, upload wire.MultipartUpload) {
	body, err := c.auth.Body(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if body.Length() > maxCompleteBody {
		writeError(w, r, &sigv4.Error{Status: http.StatusBadRequest, Code: codeMalformedXML, Message: "the request is too large"})
		return
	}
	raw, err := s.readStalling(w, body)
	if err != nil {
		writeError(w, r, err)
		return
	}
	var parsed completeBody
	if xml.Unmarshal(raw, &parsed) != nil || len(parsed.Parts) == 0 {
		writeError(w, r, &sigv4.Error{Status: http.StatusBadRequest, Code: codeMalformedXML, Message: "the request must list the parts"})
		return
	}
	parts := make([]wire.PartRef, 0, len(parsed.Parts))
	for _, p := range parsed.Parts {
		parts = append(parts, wire.PartRef{Number: p.PartNumber, ETag: p.ETag})
	}
	done, err := s.cfg.Control.CompleteMultipart(r.Context(), wire.MultipartCompleteRequest{MultipartUpload: upload, Parts: parts})
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeXML(w, http.StatusOK, completeResult{Xmlns: s3Namespace, Bucket: upload.Bucket, Key: upload.Key, ETag: done.ETag})
}

type listPartsResult struct {
	XMLName              xml.Name   `xml:"ListPartsResult"`
	Xmlns                string     `xml:"xmlns,attr"`
	Bucket               string     `xml:"Bucket"`
	Key                  string     `xml:"Key"`
	UploadID             string     `xml:"UploadId"`
	PartNumberMarker     int32      `xml:"PartNumberMarker"`
	NextPartNumberMarker int32      `xml:"NextPartNumberMarker,omitempty"`
	MaxParts             int32      `xml:"MaxParts"`
	IsTruncated          bool       `xml:"IsTruncated"`
	Parts                []partItem `xml:"Part"`
}

type partItem struct {
	PartNumber   int32  `xml:"PartNumber"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
}

func (s *Server) listParts(w http.ResponseWriter, r *http.Request, c caller, upload wire.MultipartUpload) {
	after, maxParts := parseCount(c.query.Get("part-number-marker")), parseCount(c.query.Get("max-parts"))
	if maxParts == 0 {
		maxParts = 1000
	}
	page, err := s.cfg.Control.ListParts(r.Context(), wire.MultipartListRequest{MultipartUpload: upload, After: after, MaxParts: maxParts})
	if err != nil {
		writeError(w, r, err)
		return
	}
	result := listPartsResult{
		Xmlns: s3Namespace, Bucket: upload.Bucket, Key: upload.Key, UploadID: upload.UploadID,
		PartNumberMarker: after, MaxParts: maxParts, IsTruncated: page.Truncated, Parts: []partItem{},
	}
	if page.Truncated {
		result.NextPartNumberMarker = page.NextAfter
	}
	for _, p := range page.Parts {
		result.Parts = append(result.Parts, partItem{PartNumber: p.Number, LastModified: iso(p.LastModified), ETag: p.ETag, Size: p.Size})
	}
	writeXML(w, http.StatusOK, result)
}

// parseCount reads a non-negative count; anything else is 0, the default.
func parseCount(raw string) int32 {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > 10000 {
		return 0
	}
	return int32(n)
}
