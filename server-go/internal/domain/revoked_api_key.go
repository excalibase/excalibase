package domain

import "time"

// RevokedAPIKey is a row of the revoked list (EXC-1221): tokens this key made
// before RevokedAt are refused until they have all expired.
type RevokedAPIKey struct {
	ProjectID string    `json:"projectId"`
	KeyID     int64     `json:"keyId"`
	RevokedAt time.Time `json:"revokedAt"`
}
