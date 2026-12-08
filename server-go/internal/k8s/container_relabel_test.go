package k8s

import (
	"context"
	"errors"
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const legacyNamespace = "org1-proj-legacy"

// legacyProjectNamespace is a project namespace made before containers existed: no container label.
func legacyProjectNamespace(t *testing.T, org string) *corev1.Namespace {
	t.Helper()
	labels, err := ProjectNamespaceLabels(org)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: legacyNamespace, Labels: labels}}
}

func namespaceLabels(t *testing.T, c *Client, name string) map[string]string {
	t.Helper()
	ns, err := c.clientset.CoreV1().Namespaces().Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return ns.Labels
}

func TestLabelContainerNamespaceAddsOnlyTheContainerLabel(t *testing.T) {
	before := legacyProjectNamespace(t, "org1")
	c := newFakeClient(before.DeepCopy())
	if err := c.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", testContainerID); err != nil {
		t.Fatalf("relabel: %v", err)
	}
	want := maps.Clone(before.Labels)
	want[ContainerLabelKey] = testContainerID
	if got := namespaceLabels(t, c, legacyNamespace); !maps.Equal(got, want) {
		t.Errorf("labels = %v, want exactly %v", got, want)
	}
	if err := c.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", testContainerID); err != nil {
		t.Errorf("a namespace already labelled for its own container must be left as it is: %v", err)
	}
}

func TestLabelContainerNamespaceNeverMovesANamespaceToAnotherContainer(t *testing.T) {
	c := newFakeClient(legacyProjectNamespace(t, "org1"))
	if err := c.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", testContainerID); err != nil {
		t.Fatal(err)
	}
	err := c.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", otherContainerID)
	if !errors.Is(err, ErrContainerLabelConflict) {
		t.Errorf("relabelling to another container must be refused, got %v", err)
	}
	if got := namespaceLabels(t, c, legacyNamespace)[ContainerLabelKey]; got != testContainerID {
		t.Errorf("the label moved to %q", got)
	}
}

func TestLabelContainerNamespaceRefusesWhatIsNotThisOrgsProjectNamespace(t *testing.T) {
	other := legacyProjectNamespace(t, "org2")
	platform := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: legacyNamespace, Labels: map[string]string{"excalibase.io/type": "platform", "excalibase.io/org": "org1"}}}
	for name, ns := range map[string]*corev1.Namespace{"another org's": other, "a platform": platform} {
		c := newFakeClient(ns)
		if err := c.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", testContainerID); err == nil {
			t.Errorf("%s namespace was labelled into the container", name)
		}
		if _, labelled := namespaceLabels(t, c, legacyNamespace)[ContainerLabelKey]; labelled {
			t.Errorf("%s namespace carries the container label", name)
		}
	}
}

func TestLabelContainerNamespaceRefusesABadContainer(t *testing.T) {
	c := newFakeClient(legacyProjectNamespace(t, "org1"))
	if err := c.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", "proj-legacy"); !errors.Is(err, ErrContainerRequired) {
		t.Errorf("want ErrContainerRequired, got %v", err)
	}
}

func TestLabelContainerNamespaceAnswersAMissingNamespace(t *testing.T) {
	c := newFakeClient()
	if err := c.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", testContainerID); !errors.Is(err, ErrNamespaceMissing) {
		t.Errorf("want ErrNamespaceMissing, got %v", err)
	}
}

func TestMockLabelContainerNamespaceLabelsLikeTheRealClient(t *testing.T) {
	m := NewMockClient()
	if err := m.CreateProjectNamespace(context.Background(), legacyNamespace, "org1"); err != nil {
		t.Fatal(err)
	}
	if err := m.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", testContainerID); err != nil {
		t.Fatal(err)
	}
	if got := m.NamespaceLabels[legacyNamespace][ContainerLabelKey]; got != testContainerID {
		t.Errorf("container label = %q", got)
	}
	if err := m.LabelContainerNamespace(context.Background(), legacyNamespace, "org1", otherContainerID); !errors.Is(err, ErrContainerLabelConflict) {
		t.Errorf("want ErrContainerLabelConflict, got %v", err)
	}
	if err := m.LabelContainerNamespace(context.Background(), "org1-gone", "org1", testContainerID); !errors.Is(err, ErrNamespaceMissing) {
		t.Errorf("want ErrNamespaceMissing, got %v", err)
	}
}
