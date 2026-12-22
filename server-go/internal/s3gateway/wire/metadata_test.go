package wire

import (
	"strings"
	"testing"
)

// S3 limits user-defined metadata to 2 KB: the sum of the UTF-8 bytes of every key and value (AWS S3 user guide,
// "Working with object metadata").
func TestCheckUserMetadata_AllowsExactlyTheLimit(t *testing.T) {
	atLimit := map[string]string{"k": strings.Repeat("v", MaxUserMetadataBytes-1)}
	if err := CheckUserMetadata(atLimit); err != nil {
		t.Fatalf("2048 bytes must pass: %v", err)
	}
	over := map[string]string{"k": strings.Repeat("v", MaxUserMetadataBytes)}
	if err := CheckUserMetadata(over); err == nil {
		t.Fatal("2049 bytes must be refused")
	}
}

func TestCheckUserMetadata_CountsKeysAndMultibyteValues(t *testing.T) {
	// 700 three-byte characters are 2100 bytes: within 2048 characters, over 2048 bytes.
	if err := CheckUserMetadata(map[string]string{"k": strings.Repeat("€", 700)}); err == nil {
		t.Fatal("the limit counts bytes, not characters")
	}
	if err := CheckUserMetadata(map[string]string{strings.Repeat("k", MaxUserMetadataBytes+1): ""}); err == nil {
		t.Fatal("the limit counts the keys too")
	}
	if err := CheckUserMetadata(nil); err != nil {
		t.Fatalf("no metadata is fine: %v", err)
	}
}
