package iam

import (
	"encoding/json"
	"fmt"
)

// DocumentVersion is the only policy document version there is.
const DocumentVersion = 1

// Limits of a policy document, checked before any parsing or compiling.
const (
	MaxStatements    = 32
	MaxDocumentBytes = 16 * 1024
	// The resource caps bound what a containment check and the lookups of a policy write cost.
	MaxResourcesPerStatement = 100
	MaxResourcesPerDocument  = 200
)

// Effect is what a matching statement does.
type Effect string

const (
	Allow Effect = "allow"
	Deny  Effect = "deny"
)

// Statement grants or denies every listed action on every listed resource.
type Statement struct {
	Effect    Effect   `json:"effect"`
	Actions   []string `json:"actions"`
	Resources []string `json:"resources"`
}

// Document is a policy as stored and shown to people.
type Document struct {
	Version    int         `json:"version"`
	Statements []Statement `json:"statements"`
}

// Encode is the canonical JSON of a document that ParseDocument accepts again.
func (d Document) Encode() ([]byte, error) {
	encoded, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("encode policy document: %w", err)
	}
	return encoded, nil
}

// DocumentError says what is wrong with a document and, when it is one
// statement's fault, which one (0-based). It never carries more than a short
// quote of what the caller sent.
type DocumentError struct {
	Statement int
	Reason    string
}

func (e *DocumentError) Error() string {
	if e.Statement < 0 {
		return "policy document: " + e.Reason
	}
	return fmt.Sprintf("policy document: statements[%d]: %s", e.Statement, e.Reason)
}

func documentError(statement int, format string, args ...any) error {
	return &DocumentError{Statement: statement, Reason: fmt.Sprintf(format, args...)}
}

// copyDocument gives a document of its own, so nothing aliases a caller's slices.
func copyDocument(d Document) Document {
	out := Document{Version: d.Version, Statements: make([]Statement, len(d.Statements))}
	for i, statement := range d.Statements {
		out.Statements[i] = Statement{
			Effect:    statement.Effect,
			Actions:   append([]string(nil), statement.Actions...),
			Resources: append([]string(nil), statement.Resources...),
		}
	}
	return out
}
