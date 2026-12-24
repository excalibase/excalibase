package engineproxy

import (
	"encoding/json"
	"net/http"
	"strings"
)

// What the connect checks call what they refuse.
const (
	memberBodyError = "network member body: %v"
	connectWhat     = "network connect"
	endpointWhat    = "network EndpointConfig"
	aliasesField    = "Aliases"
)

// checkOwnName admits a managed platform container, a database, onto a project network under
// <its own name>.apps.internal and nothing else (EXC-1224): apps search that domain, and it answers for no one but
// itself. It says false, with no error, for a connect that asks for something else.
func (h *Handler) checkOwnName(r *http.Request, network string, body []byte) (bool, error) {
	var member map[string]any
	if err := json.Unmarshal(body, &member); err != nil {
		return false, refuse(memberBodyError, err)
	}
	endpoint, _ := member["EndpointConfig"].(map[string]any)
	aliases, _ := endpoint[aliasesField].([]any)
	if len(aliases) != 1 {
		return false, nil
	}
	alias, _ := aliases[0].(string)
	name, _ := member["Container"].(string)
	label, found := strings.CutSuffix(alias, "."+AppServiceDomain)
	if !found || name == "" || name == h.policy.EdgeContainer || !strings.HasPrefix(label, h.policy.ContainerPrefix) {
		return false, nil
	}
	if err := checkOwnNameSpelling(member, endpoint); err != nil {
		return true, err
	}
	container, err := h.inspectGuarded(r.Context(), name)
	if err != nil {
		return true, err
	}
	// That it is managed is checked with every other member, once this says the alias may stay.
	if strings.TrimPrefix(container.Name, "/") != label {
		return true, refuse("%s may answer only to its own name", name)
	}
	if network == h.policy.NetworkPrefix+BuildEgressNetwork {
		return true, refuse(buildEgressAlone, network)
	}
	return true, nil
}

// checkOwnNameSpelling admits endpoint settings that carry the alias and nothing else, each field spelled as the
// engine reads it.
func checkOwnNameSpelling(member, endpoint map[string]any) error {
	if err := checkSpelling(connectWhat, member, connectNames...); err != nil {
		return err
	}
	if err := checkObjectSpelling(endpointWhat, endpoint, endpointNames); err != nil {
		return err
	}
	for field, value := range endpoint {
		if field != aliasesField && !isZero(value) {
			return refuse("network endpoint %s may not be set", field)
		}
	}
	return nil
}
