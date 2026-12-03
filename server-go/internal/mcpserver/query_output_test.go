package mcpserver

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

func TestQueryOutputGivesAgentsTheGuideOnARefusal(t *testing.T) {
	_, err := queryOutput(schema.QueryResult{Error: "The table is busy", Guide: schema.PostgresSchemaChangeGuide})
	if err == nil || !strings.Contains(err.Error(), schema.PostgresSchemaChangeGuide) {
		t.Fatalf("want an error naming the guide, got %v", err)
	}
}

func TestQueryOutputRefusalWithoutGuideStaysPlain(t *testing.T) {
	_, err := queryOutput(schema.QueryResult{Error: "syntax error", Notice: "check the quote"})
	if err == nil || strings.Contains(err.Error(), "Guide") || !strings.Contains(err.Error(), "check the quote") {
		t.Fatalf("unexpected %v", err)
	}
}
