package storagesvc

import (
	"strings"
	"testing"
)

// The upload API's field is mimeType and the function runtime's is contentType: a refusal names the one the
// caller can find in their own request.
func TestARefusedMediaTypeNamesTheUploadField(t *testing.T) {
	for _, value := range []string{"", "image", "a/b c="} {
		_, err := normaliseMIME(value)
		if err == nil || !strings.Contains(err.Error(), "mimeType (the content type)") {
			t.Errorf("%q: %v", value, err)
		}
	}
}
