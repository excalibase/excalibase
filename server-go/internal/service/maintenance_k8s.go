package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	maintenanceRollTimeout   = 30 * time.Minute
	maintenanceRevertTimeout = 15 * time.Minute
	maintenancePoll          = 10 * time.Second
	cnpgClusterLabel         = "cnpg.io/cluster"
	cnpgPodRoleLabel         = "cnpg.io/podRole"
	cnpgInstanceRole         = "instance"
	cnpgInstancesField       = "instances"
	cnpgStatusField          = "status"
	readClusterFormat        = "read cluster: %w"
)

// K8sMaintenancePatcherConfig wires the patcher; zero timings take the defaults.
type K8sMaintenancePatcherConfig struct {
	Client        k8s.KubeClient
	RollTimeout   time.Duration
	RevertTimeout time.Duration
	Poll          time.Duration
	Now           func() time.Time
	Sleep         func(context.Context, time.Duration) error
}

// K8sMaintenancePatcher updates a CNPG cluster to the catalogue's newest image
// of its own major by changing spec.imageName and nothing else: the operator
// then rolls the replicas first and moves the primary with a switchover
// (primaryUpdateMethod, set when the cluster is built), so an HA database
// loses only the switchover. The patcher never edits instances or pods.
type K8sMaintenancePatcher struct {
	client        k8s.KubeClient
	rollTimeout   time.Duration
	revertTimeout time.Duration
	poll          time.Duration
	now           func() time.Time
	sleep         func(context.Context, time.Duration) error
}

func NewK8sMaintenancePatcher(cfg K8sMaintenancePatcherConfig) *K8sMaintenancePatcher {
	p := &K8sMaintenancePatcher{client: cfg.Client, rollTimeout: cfg.RollTimeout, revertTimeout: cfg.RevertTimeout, poll: cfg.Poll, now: cfg.Now, sleep: cfg.Sleep}
	if p.rollTimeout <= 0 {
		p.rollTimeout = maintenanceRollTimeout
	}
	if p.revertTimeout <= 0 {
		p.revertTimeout = maintenanceRevertTimeout
	}
	if p.poll <= 0 {
		p.poll = maintenancePoll
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.sleep == nil {
		p.sleep = sleepCtx
	}
	return p
}

func maintenanceClusterName(inst *domain.DatabaseInstance) string {
	return inst.Infra.PostgresCluster()
}

func (p *K8sMaintenancePatcher) cluster(ctx context.Context, inst *domain.DatabaseInstance) (*unstructured.Unstructured, error) {
	cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, maintenanceClusterName(inst))
	if err != nil {
		return nil, fmt.Errorf(readClusterFormat, err)
	}
	return cluster.DeepCopy(), nil
}

// Prepare plans the update, or refuses it: the data must be on the project's
// own major, the cluster healthy, and a verified way back must exist.
func (p *K8sMaintenancePatcher) Prepare(ctx context.Context, inst *domain.DatabaseInstance) (MaintenancePlan, error) {
	target, err := config.PostgresImage(inst.PostgresVersion)
	if err != nil {
		return MaintenancePlan{}, err
	}
	cluster, err := p.cluster(ctx, inst)
	if err != nil {
		return MaintenancePlan{}, err
	}
	major, err := strconv.ParseInt(inst.PostgresVersion, 10, 64)
	if dataMajor, known := k8s.ClusterDataMajor(cluster); err != nil || !known || dataMajor != major {
		return MaintenancePlan{}, fmt.Errorf("the cluster's data is not on postgres %s; a major change is never made here", inst.PostgresVersion)
	}
	current := specImage(cluster)
	if !imageTagIsMajor(current, inst.PostgresVersion) {
		return MaintenancePlan{}, fmt.Errorf("the cluster's image %q is not a release of postgres %s", current, inst.PostgresVersion)
	}
	if current == target {
		return MaintenancePlan{}, ErrMaintenanceNothingToDo
	}
	if k8s.ClusterWarmFenced(cluster) {
		return MaintenancePlan{}, ErrMaintenanceAsleep
	}
	if !k8s.ClusterFullyServing(cluster) {
		return MaintenancePlan{}, errors.New("the cluster is not healthy, so it is not changed")
	}
	if err := p.backupHealth(ctx, inst, cluster); err != nil {
		return MaintenancePlan{}, err
	}
	return MaintenancePlan{Major: inst.PostgresVersion, FromImage: current, ToImage: target}, nil
}

// imageTagIsMajor: the image reads repository:major@digest, the form every
// catalogue image takes, and the tag is the project's major.
func imageTagIsMajor(image, major string) bool {
	reference, _, _ := strings.Cut(image, "@")
	slash := strings.LastIndex(reference, "/")
	tag := ""
	if colon := strings.LastIndex(reference, ":"); colon > slash {
		tag = reference[colon+1:]
	}
	return tag != "" && tag == major
}

// Budget is the longest a roll and its rollback take together.
func (p *K8sMaintenancePatcher) Budget() time.Duration { return p.rollTimeout + p.revertTimeout }

// RevertSafe: the cluster still names plan.ToImage and its data is still on
// plan.Major, so putting plan.FromImage back undoes this update only.
func (p *K8sMaintenancePatcher) RevertSafe(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (bool, error) {
	cluster, err := p.cluster(ctx, inst)
	if err != nil {
		return false, err
	}
	major, parseErr := strconv.ParseInt(plan.Major, 10, 64)
	dataMajor, known := k8s.ClusterDataMajor(cluster)
	return parseErr == nil && known && dataMajor == major && specImage(cluster) == plan.ToImage, nil
}

// AlreadyBack: the cluster names plan.FromImage and its data is on plan.Major.
func (p *K8sMaintenancePatcher) AlreadyBack(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (bool, error) {
	cluster, err := p.cluster(ctx, inst)
	if err != nil {
		return false, err
	}
	major, parseErr := strconv.ParseInt(plan.Major, 10, 64)
	dataMajor, known := k8s.ClusterDataMajor(cluster)
	return parseErr == nil && known && dataMajor == major && specImage(cluster) == plan.FromImage, nil
}

// backupHealth: archiving is configured and not failing, no backup is running,
// and at least one backup completed.
func (p *K8sMaintenancePatcher) backupHealth(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	if _, _, ok := k8s.ClusterArchive(cluster); !ok {
		return fmt.Errorf("%w: backups are not turned on", ErrMaintenanceBackupUnhealthy)
	}
	if failing := k8s.ArchivingFailures([]*unstructured.Unstructured{cluster}); len(failing) > 0 {
		return fmt.Errorf("%w: WAL archiving is failing", ErrMaintenanceBackupUnhealthy)
	}
	backups, err := p.client.ListCRDs(ctx, k8s.CNPGBackupGVR, inst.Namespace)
	if err != nil {
		return fmt.Errorf("%w: list backups: %v", ErrMaintenanceBackupUnhealthy, err)
	}
	completed := false
	for _, backup := range backups {
		switch backupRefOf(inst.ProjectID, backup).Status {
		case backupStatusInProgress:
			return fmt.Errorf("%w: a backup is running", ErrMaintenanceBackupUnhealthy)
		case backupStatusCompleted:
			completed = true
		}
	}
	if !completed {
		return fmt.Errorf("%w: no completed backup yet", ErrMaintenanceBackupUnhealthy)
	}
	return nil
}

// Roll points the cluster at plan.ToImage and waits until every instance runs it.
func (p *K8sMaintenancePatcher) Roll(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) error {
	if err := p.setImage(ctx, inst, plan.ToImage); err != nil {
		return fmt.Errorf("set image: %w", err)
	}
	return p.waitServing(ctx, inst, plan.ToImage, p.rollTimeout)
}

// Revert points the cluster back at plan.FromImage and waits until it serves.
func (p *K8sMaintenancePatcher) Revert(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) error {
	if err := p.setImage(ctx, inst, plan.FromImage); err != nil {
		return fmt.Errorf("set image back: %w", err)
	}
	if err := p.waitServing(ctx, inst, plan.FromImage, p.revertTimeout); err != nil {
		return fmt.Errorf("the previous image did not serve: %w", err)
	}
	return nil
}

// Serving reports whether the cluster runs plan.ToImage on every instance now.
func (p *K8sMaintenancePatcher) Serving(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (bool, error) {
	return p.servingOn(ctx, inst, plan.ToImage)
}

func (p *K8sMaintenancePatcher) setImage(ctx context.Context, inst *domain.DatabaseInstance, image string) error {
	var err error
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		var cluster *unstructured.Unstructured
		if cluster, err = p.cluster(ctx, inst); err != nil {
			return err
		}
		if err = unstructured.SetNestedField(cluster.Object, image, "spec", "imageName"); err != nil {
			return err
		}
		if err = p.client.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, cluster); !apierrors.IsConflict(err) {
			return err
		}
	}
	return err
}

func (p *K8sMaintenancePatcher) waitServing(ctx context.Context, inst *domain.DatabaseInstance, image string, timeout time.Duration) error {
	deadline := p.now().Add(timeout)
	for p.now().Before(deadline) {
		if err := p.sleep(ctx, p.poll); err != nil {
			return err
		}
		serving, err := p.servingOn(ctx, inst, image)
		if err != nil {
			log.Printf("maintenance %s: read cluster: %v", inst.ProjectID, err)
			continue
		}
		if serving {
			return nil
		}
	}
	return ErrMaintenanceUnhealthy
}

// servingOn: the spec names image, CNPG reports every instance ready, and every
// instance pod runs image and is ready (the cluster's own status can still read
// healthy for a moment before the operator starts the roll).
func (p *K8sMaintenancePatcher) servingOn(ctx context.Context, inst *domain.DatabaseInstance, image string) (bool, error) {
	cluster, err := p.cluster(ctx, inst)
	if err != nil {
		return false, err
	}
	if specImage(cluster) != image || !k8s.ClusterFullyServing(cluster) {
		return false, nil
	}
	instances, _, _ := unstructured.NestedInt64(cluster.Object, cnpgStatusField, cnpgInstancesField)
	name := maintenanceClusterName(inst)
	pods, err := p.client.GetPods(ctx, inst.Namespace, cnpgClusterLabel+"="+name+","+cnpgPodRoleLabel+"="+cnpgInstanceRole)
	if err != nil {
		return false, err
	}
	onImage := int64(0)
	for i := range pods {
		pod := &pods[i]
		if pod.Labels[cnpgClusterLabel] != name || pod.Labels[cnpgPodRoleLabel] != cnpgInstanceRole {
			continue
		}
		if !podRunsReady(pod, image) {
			return false, nil
		}
		onImage++
	}
	return onImage == instances, nil
}

func podRunsReady(pod *corev1.Pod, image string) bool {
	runs := false
	for _, container := range pod.Spec.Containers {
		if container.Name == cnpgPostgresContainer && container.Image == image {
			runs = true
		}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
			return runs
		}
	}
	return false
}
