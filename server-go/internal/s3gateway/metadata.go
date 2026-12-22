package s3gateway

import (
	"mime"
	"net/http"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

// canonicalMetadataPrefix is wire.MetadataHeaderPrefix as net/http spells a header name.
var canonicalMetadataPrefix = http.CanonicalHeaderKey(wire.MetadataHeaderPrefix)

// userMetadata reads the x-amz-meta-* headers of a put the way S3 does: names lowercase and without the prefix,
// the values of one name joined with a comma, an RFC 2047 value decoded. Every such header must be covered by the
// signature, as S3 insists, so nothing is added to a signed request on its way. Over 2 KB is S3's
// MetadataTooLarge.
func userMetadata(auth *sigv4.Auth, header http.Header) (map[string]string, error) {
	var metadata map[string]string
	decoder := new(mime.WordDecoder)
	for name, values := range header {
		if !strings.HasPrefix(name, canonicalMetadataPrefix) || len(name) == len(canonicalMetadataPrefix) {
			continue
		}
		if !auth.Signs(name) {
			return nil, &sigv4.Error{Status: http.StatusForbidden, Code: "AccessDenied", Message: "there were headers present in the request which were not signed"}
		}
		decoded := make([]string, len(values))
		for i, value := range values {
			decoded[i] = decodeMetadataValue(decoder, value)
		}
		if metadata == nil {
			metadata = map[string]string{}
		}
		metadata[strings.ToLower(name[len(canonicalMetadataPrefix):])] = strings.Join(decoded, ",")
	}
	if wire.CheckUserMetadata(metadata) != nil {
		return nil, &sigv4.Error{Status: http.StatusBadRequest, Code: "MetadataTooLarge", Message: "your metadata headers exceed the maximum allowed metadata size"}
	}
	return metadata, nil
}

// hasUserMetadata is whether the request carries any x-amz-meta-* header.
func hasUserMetadata(header http.Header) bool {
	for name := range header {
		if strings.HasPrefix(name, canonicalMetadataPrefix) && len(name) > len(canonicalMetadataPrefix) {
			return true
		}
	}
	return false
}

func decodeMetadataValue(decoder *mime.WordDecoder, value string) string {
	if decoded, err := decoder.DecodeHeader(value); err == nil {
		return decoded
	}
	return value
}

// setMetadataHeaders returns an object's metadata as S3 does: the prefix back on, and a value that is not plain
// ASCII encoded as RFC 2047 so it is safe in a header.
func setMetadataHeaders(w http.ResponseWriter, metadata map[string]string) {
	names := make([]string, 0, len(metadata))
	for name := range metadata {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w.Header().Set(wire.MetadataHeaderPrefix+name, headerSafe(metadata[name]))
	}
}

func headerSafe(value string) string {
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 || (value[i] < 0x20 && value[i] != '\t') || value[i] == 0x7f {
			return mime.BEncoding.Encode("UTF-8", value)
		}
	}
	return value
}
