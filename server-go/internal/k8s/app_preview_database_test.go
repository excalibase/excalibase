package k8s

import (
	"context"
	"reflect"
	"strconv"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EXC-660: a preview the Admin let read the project's database reaches the database pods on their port, and nothing
// else of the project. Every other preview, and every other app, is as it was.

func TestPreviewDatabase_PodsCarryTheLabelOnlyWhenTheAdminLetItRead(t *testing.T) {
	app := previewApp()
	app.PreviewDatabase = true
	opted := mustRender(t, app, newResolver())
	if opted.Deployment.Spec.Template.Labels[previewDatabaseLabelKey] != "true" || opted.Deployment.Labels[previewDatabaseLabelKey] != "true" {
		t.Fatalf("labels %v / %v", opted.Deployment.Labels, opted.Deployment.Spec.Template.Labels)
	}
	if _, selects := opted.Deployment.Spec.Selector.MatchLabels[previewDatabaseLabelKey]; selects {
		t.Fatal("the label is in the immutable selector")
	}
	plain := mustRender(t, previewApp(), newResolver())
	if _, has := plain.Deployment.Labels[previewDatabaseLabelKey]; has {
		t.Fatal("a preview the Admin did not opt in carries the label")
	}
	ordinary := fullApp()
	ordinary.PreviewDatabase = true // never set on an app that is no preview, but if it were, it opens nothing
	if _, has := mustRender(t, ordinary, newResolver()).Deployment.Labels[previewDatabaseLabelKey]; has {
		t.Fatal("an app that is no preview carries the label")
	}
}

func TestPreviewDatabase_EgressOpensOnlyThePostgresPortOfTheDatabasePods(t *testing.T) {
	app := previewApp()
	app.Env = nil // no database reference at all: the opt-in alone opens the database
	app.PreviewDatabase = true
	spec := egressSpec(t, mustRender(t, app, newResolver()))
	var database []ciliumEgressRule
	for _, rule := range spec.Egress {
		for _, selector := range rule.ToEndpoints {
			if selector.MatchLabels[podNamespaceKey] != "kube-system" {
				database = append(database, rule)
			}
		}
	}
	want := []ciliumEgressRule{{
		ToEndpoints: []metav1.LabelSelector{{MatchLabels: databasePodLabels()}},
		ToPorts:     []ciliumPortRule{{Ports: []ciliumPort{{Port: strconv.Itoa(postgresPortNumber), Protocol: protocolTCP}}}},
	}}
	if !reflect.DeepEqual(database, want) {
		t.Fatalf("rules reaching pods besides kube-dns: %+v, want %+v", database, want)
	}
}

func TestPreviewDatabase_DenyKeepsEveryPodButTheDatabaseOutOfReach(t *testing.T) {
	app := previewApp()
	app.PreviewDatabase = true
	spec := egressSpec(t, mustRender(t, app, newResolver()))
	var denies []metav1.LabelSelector
	for _, rule := range spec.EgressDeny {
		denies = append(denies, rule.ToEndpoints...)
	}
	want := []metav1.LabelSelector{{
		MatchLabels:      map[string]string{podNamespaceKey: testNamespace},
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: cnpgPodRoleKey, Operator: metav1.LabelSelectorOpNotIn, Values: []string{cnpgInstanceRole}}},
	}}
	if !reflect.DeepEqual(denies, want) {
		t.Fatalf("pod denies %+v, want %+v", denies, want)
	}
}

func TestPreviewDatabase_APreviewWithoutTheOptInStillGetsNoDatabaseAndTheWholeDeny(t *testing.T) {
	spec := egressSpec(t, mustRender(t, previewApp(), newResolver()))
	for _, rule := range spec.Egress {
		for _, selector := range rule.ToEndpoints {
			if _, isDatabase := selector.MatchLabels[cnpgPodRoleKey]; isDatabase {
				t.Fatalf("a preview without the opt-in may reach the database: %+v", rule)
			}
		}
	}
	for _, rule := range spec.EgressDeny {
		for _, selector := range rule.ToEndpoints {
			if len(selector.MatchExpressions) != 0 {
				t.Fatalf("the deny of a preview without the opt-in has an exception: %+v", selector)
			}
		}
	}
}

// Turning the setting off takes the reach from the running preview now: its egress policy is the one a preview
// without the opt-in gets, and its Deployment no longer carries the label the namespace fence lets past.
func TestWithdrawPreviewDatabase_RunningPreviewLosesTheReachAtOnce(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := previewApp()
	app.PreviewDatabase = true
	deployedApp(t, c, app)
	if err := c.WithdrawPreviewDatabase(context.Background(), testNamespace, app.ID, app.Name); err != nil {
		t.Fatal(err)
	}
	live, err := c.GetCRD(context.Background(), CiliumNetworkPolicyGVR, testNamespace, AppEgressPolicyName(app.Name))
	if err != nil {
		t.Fatal(err)
	}
	plain := mustRender(t, previewApp(), newResolver())
	if !reflect.DeepEqual(live.Object["spec"], plain.EgressPolicy.Object["spec"]) {
		t.Fatalf("live spec %v\nwant   %v", live.Object["spec"], plain.EgressPolicy.Object["spec"])
	}
	deployment, err := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), AppObjectName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := deployment.Labels[previewDatabaseLabelKey]; has {
		t.Fatalf("the Deployment keeps the label: %v", deployment.Labels)
	}
	if _, has := deployment.Spec.Template.Labels[previewDatabaseLabelKey]; has {
		t.Fatalf("the pods keep the label: %v", deployment.Spec.Template.Labels)
	}
}

func TestWithdrawPreviewDatabase_APreviewThatIsGoneIsNothingToWithdraw(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	if err := c.WithdrawPreviewDatabase(context.Background(), testNamespace, "gone", "pv-gone"); err != nil {
		t.Fatal(err)
	}
}
