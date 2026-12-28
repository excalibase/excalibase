package imagedigest

import (
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"oras.land/oras-go/v2/registry/remote"
)

// PullTokens signs a pull token for one of a project's own repositories on the platform's registry.
type PullTokens interface {
	PullToken(projectID, repository string) (string, error)
}

// ownRegistryClient reads our own registry with a token we sign ourselves (EXC-1386). The registry's
// 401 names a token realm on a private address for the nodes, which the registry library rightly
// refuses to follow; we are that token service, so no realm is asked and no password is sent.
type ownRegistryClient struct {
	client *http.Client
	token  string
}

// newOwnRegistryClient signs for the project cred names, which refuses another project's repository.
// A redirect is not followed: the registry never sends one.
func newOwnRegistryClient(tokens PullTokens, client *http.Client, repository string, cred *apphost.RegistryCredential) (remote.Client, error) {
	if cred == nil {
		return nil, ErrDenied
	}
	token, err := tokens.PullToken(cred.Username, repository)
	if err != nil {
		log.Printf("sign a pull token for %s on %s: %v", cred.Username, repository, err)
		return nil, ErrDenied
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ownRegistryClient{client: &noRedirect, token: token}, nil
}

func (c *ownRegistryClient) Do(req *http.Request) (*http.Response, error) {
	signed := req.Clone(req.Context())
	signed.Header.Set("Authorization", "Bearer "+c.token)
	return c.client.Do(signed)
}
