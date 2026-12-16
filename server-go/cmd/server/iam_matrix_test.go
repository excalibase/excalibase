package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	matrixContainerA = "prj-aaaaaaaaaaaa"
	matrixContainerB = "prj-bbbbbbbbbbbb"
)

// matrixIAM is the platform store the shadow check reads in the matrix: the two
// orgs and two projects the matrix seeds, and the members the fake platform holds.
// blind makes the check see nobody's attachments, which the matrix must notice.
type matrixIAM struct {
	platform *fakePlatform
	blind    bool
}

var matrixContainers = map[string]*domain.Project{
	matrixContainerA: {ID: matrixContainerA, OrgID: matrixOrgA, Status: domain.ProjectActive},
	matrixContainerB: {ID: matrixContainerB, OrgID: matrixOrgB, Status: domain.ProjectActive},
}

var matrixContainerOf = map[string]string{matrixProjectA: matrixContainerA, matrixProjectB: matrixContainerB}

func (m *matrixIAM) FindOrgByID(_ context.Context, id string) (*domain.Org, error) {
	if id != matrixOrgA && id != matrixOrgB {
		return nil, storage.ErrContainerNotFound
	}
	return &domain.Org{ID: id}, nil
}

func (m *matrixIAM) FindProject(_ context.Context, id string) (*domain.Project, error) {
	if project := matrixContainers[id]; project != nil {
		return project, nil
	}
	return nil, storage.ErrContainerNotFound
}

func (m *matrixIAM) ProjectForDatabase(ctx context.Context, key string) (*domain.Project, error) {
	return m.FindProject(ctx, matrixContainerOf[key])
}

func (m *matrixIAM) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	_, found := matrixContainerOf[alias]
	return alias, found, nil
}

func (m *matrixIAM) Attachments(ctx context.Context, orgID, userID string) ([]iam.Attachment, error) {
	member, err := m.platform.GetOrgMember(ctx, orgID, userID)
	if m.blind || err != nil || member == nil {
		return nil, err
	}
	policy, found := iam.ManagedForRole(member.Role)
	if !found {
		return nil, nil
	}
	return []iam.Attachment{{Managed: policy.ID(), Scope: iam.ScopeAll}}, nil
}

func (m *matrixIAM) PolicyDocument(context.Context, string, string, int) ([]byte, error) {
	return nil, fmt.Errorf("the matrix attaches managed policies only")
}

// shadowSink gathers what the shadow check reports, request by request.
var timestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)

// differsPerRouter are the answers each router builds on its own: the process metrics, and a
// signing key made when the router is, so two routers never give the same bytes.
var differsPerRouter = map[string]bool{"/metrics": true, "/api/vault/pki/public-key": true}

// stable masks the clock in a body, which is what two answers to the same request differ by.
// A list some handlers build from a map comes in any order, so the bytes are compared as a set.
func stable(body string) string {
	masked := []byte(timestamp.ReplaceAllString(body, "<time>"))
	slices.Sort(masked)
	return string(masked)
}

// The real router answers every cell of the matrix the same with the shadow
// check on as with it off.
