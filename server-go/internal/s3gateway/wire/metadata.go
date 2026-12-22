package wire

import "errors"

// MetadataHeaderPrefix starts every header a client uses for user-defined object metadata. S3 returns the prefix on
// reads and keeps the names in lowercase.
const MetadataHeaderPrefix = "x-amz-meta-"

// MaxUserMetadataBytes is S3's own limit: the sum of the UTF-8 bytes of every user-defined key and value.
const MaxUserMetadataBytes = 2048

// ErrMetadataTooLarge is metadata over MaxUserMetadataBytes.
var ErrMetadataTooLarge = errors.New("the user-defined metadata exceeds the maximum allowed size")

// CheckUserMetadata refuses metadata over S3's size limit. Names are measured without the header prefix.
func CheckUserMetadata(metadata map[string]string) error {
	total := 0
	for name, value := range metadata {
		total += len(name) + len(value)
	}
	if total > MaxUserMetadataBytes {
		return ErrMetadataTooLarge
	}
	return nil
}
