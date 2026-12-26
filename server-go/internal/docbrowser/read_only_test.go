package docbrowser

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"go.mongodb.org/mongo-driver/v2/bson"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// gatewayReadOnly is what gateway 0.117.0 answers when Postgres refuses a write as read-only (25006).
const gatewayReadOnly = "Exceeded time limit while waiting for a new primary to be elected"

// readOnlyReplies are the two shapes the refusal comes in: of the command, and of one document.
var readOnlyReplies = map[string]func(string, bson.Raw) bson.D{
	"command": func(string, bson.Raw) bson.D {
		return bson.D{{Key: "ok", Value: 0.0}, {Key: "code", Value: int32(50)}, {Key: "errmsg", Value: gatewayReadOnly}}
	},
	"one document": func(string, bson.Raw) bson.D {
		return bson.D{{Key: "ok", Value: 1.0}, {Key: "n", Value: int32(0)}, {Key: "writeErrors", Value: bson.A{
			bson.D{{Key: "index", Value: int32(0)}, {Key: "code", Value: int32(50)}, {Key: "errmsg", Value: gatewayReadOnly}},
		}}}
	},
}

// EXC-1263: the gateway's own words blame an election; the platform's record of its hold says why.
func TestARefusedWriteSaysWhatThePlatformKnowsOfTheHold(t *testing.T) {
	held := func(uploads bool) HoldReader {
		return func(context.Context, string) (bool, bool, error) { return true, uploads, nil }
	}
	for name, tc := range map[string]struct {
		hold HoldReader
		want string
		why  error
	}{
		"disk full":  {held(false), "read-only because its disk is nearly full", ErrDiskFull},
		"our files":  {held(true), "files of ours, not your data, filled its disk", ErrDiskFullOurs},
		"not held":   {func(context.Context, string) (bool, bool, error) { return false, false, nil }, "is not taking changes right now", ErrReadOnly},
		"unreadable": {func(context.Context, string) (bool, bool, error) { return false, false, errors.New("no api") }, "is not taking changes right now", ErrReadOnly},
		"no record":  {nil, "is not taking changes right now", ErrReadOnly},
	} {
		for shape, reply := range readOnlyReplies {
			svc := realService(t, gatewayThat(t, reply), false)
			svc.hold = tc.hold
			_, err := svc.Insert(context.Background(), "p", Namespace{Database: "shop", Collection: "orders"}, []byte(`{"a":1}`))
			got := PublicMessage(err)
			if !errors.Is(err, tc.why) || !errors.Is(err, ErrReadOnly) || !strings.Contains(got, tc.want) ||
				!strings.HasSuffix(got, unchanged) || strings.Contains(got, "primary") {
				t.Errorf("%s, %s: %q (%v)", name, shape, got, err)
			}
		}
	}
}

type holdCluster struct {
	annotated *unstructured.Unstructured
	err       error
}

func (c holdCluster) GetCRD(context.Context, schema.GroupVersionResource, string, string) (*unstructured.Unstructured, error) {
	return c.annotated, c.err
}

func TestTheHoldIsReadFromTheClustersRecord(t *testing.T) {
	plain := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
	projects := holdProjects{"p": {ProjectID: "p", Namespace: "ns", DeploymentMode: domain.ModeK8s, Infra: domain.InfraNames{ClusterName: "p"}}}
	for name, tc := range map[string]struct {
		cluster       *unstructured.Unstructured
		held, uploads bool
	}{
		"none":    {plain, false, false},
		"held":    {k8s.WithDiskReadOnly(plain, k8s.DiskReadOnly{}), true, false},
		"uploads": {k8s.WithDiskReadOnly(plain, k8s.DiskReadOnly{Uploads: true}), true, true},
	} {
		held, uploads, err := ClusterHold(projects, holdCluster{annotated: tc.cluster})(context.Background(), "p")
		if err != nil || held != tc.held || uploads != tc.uploads {
			t.Errorf("%s: %v %v %v", name, held, uploads, err)
		}
	}
	if _, _, err := ClusterHold(projects, holdCluster{err: errors.New("no api")})(context.Background(), "p"); err == nil {
		t.Error("an unreadable cluster must not read as no hold")
	}
}

type holdProjects map[string]*domain.DatabaseInstance

func (f holdProjects) FindByProjectID(id string) (*domain.DatabaseInstance, error) { return f[id], nil }

// Deletes and drops go through while the disk hold is on, so the refusal of a write names them (EXC-1225).
func TestTheFullDiskRefusalSaysWhatStillWorks(t *testing.T) {
	said := ErrDiskFull.Error()
	for _, right := range []string{"you can delete documents and drop collections", "adding and changing data is refused"} {
		if !strings.Contains(said, right) {
			t.Errorf("does not say %q: %s", right, said)
		}
	}
	if strings.Contains(said, "Contact us") {
		t.Errorf("sends the customer to wait for us: %s", said)
	}
}
