package mcpserver

import (
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type enumChoice struct {
	Mode string `json:"mode"`
}

func (enumChoice) enums() map[string][]any {
	return map[string][]any{"mode": {"fast", "safe"}, "absent": {"x"}}
}

// enumUnschemable has a field a JSON schema cannot describe.
type enumUnschemable struct {
	Feed chan int `json:"feed"`
}

func (enumUnschemable) enums() map[string][]any { return map[string][]any{"feed": {1}} }

func TestWithEnums_ListsTheChoicesOfAFieldAndIgnoresOnesTheInputDoesNotHave(t *testing.T) {
	definition := &mcp.Tool{Name: "choose"}
	withEnums[enumChoice](definition)
	schema, ok := definition.InputSchema.(*jsonschema.Schema)
	if !ok {
		t.Fatalf("input schema is %T", definition.InputSchema)
	}
	if got := schema.Properties["mode"].Enum; len(got) != 2 || got[0] != "fast" || got[1] != "safe" {
		t.Errorf("mode enum %v", got)
	}
}

func TestWithEnums_AnInputWithoutChoicesLeavesTheToolsSchemaAlone(t *testing.T) {
	definition := &mcp.Tool{Name: "plain"}
	withEnums[struct{ Name string }](definition)
	if definition.InputSchema != nil {
		t.Errorf("a schema was set: %v", definition.InputSchema)
	}
}

func TestWithEnums_AnInputThatHasNoSchemaFailsLoudlyNamingTheTool(t *testing.T) {
	defer func() {
		got := recover()
		message, _ := got.(string)
		if !strings.Contains(message, "tool broken: input schema") {
			t.Errorf("recovered %v", got)
		}
	}()
	withEnums[enumUnschemable](&mcp.Tool{Name: "broken"})
	t.Fatal("a tool with an impossible schema was accepted")
}
