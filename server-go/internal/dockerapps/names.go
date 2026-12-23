package dockerapps

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/filters"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Every container, network and volume the runtime makes carries these labels;
// the engine proxy acts only on what carries labelManaged.
const (
	labelManaged   = "excalibase.managed"
	labelComponent = "excalibase.component"
	labelProject   = "excalibase.project"
	labelApp       = "excalibase.app"
	labelAppName   = "excalibase.app-name"
	labelDeploy    = "excalibase.deploy"
	// labelPreDeployLimit is how many seconds a one-off pre-deploy container may run.
	labelPreDeployLimit = "excalibase.predeploy-limit-seconds"
	labelReplica        = "excalibase.replica"
	labelTier           = "excalibase.tier"
	labelCPURequest     = "excalibase.cpu-request-milli"
	labelMemoryRequest  = "excalibase.memory-request-bytes"
	labelPort           = "excalibase.port"
	labelProbe          = "excalibase.probe"
	labelDisk           = "excalibase.disk"
	labelDiskMount      = "excalibase.disk-mount"
	// labelDiskNoexec marks a container whose disk was mounted noexec when it was made (EXC-844).
	labelDiskNoexec = "excalibase.disk-noexec"
	labelGeneration = "excalibase.disk-generation"
	// labelUserns is the app's user range "base:size"; absent on what runs in the shared one.
	labelUserns = "excalibase.userns"
	// labelPreview marks the containers and networks of a pull request's preview (EXC-660).
	labelPreview = "excalibase.preview"
	// labelPreviewDatabase marks a preview that may read the project's database; it is on the project's previews' database network, by its record.
	labelPreviewDatabase = "excalibase.preview-database"
	// labelSlot is the slot a blue-green deploy runs in (EXC-918); a container without it runs in blue.
	labelSlot = "excalibase.slot"

	componentApp      = "app"
	componentDiskTool = "app-disk-tool"
)

// shortHash keeps generated names inside a DNS label: the edge dials containers by name.
func shortHash(value string, size int) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:size]
}

// appContainerName is one replica of one deploy: excalibase-app-<app>-<deploy>-<n>.
func appContainerName(projectID, appID, deployID string, replica int) string {
	return "excalibase-app-" + shortHash(projectID+"/"+appID, 12) + "-" + shortHash(deployID, 8) + "-" + strconv.Itoa(replica)
}

func (r *Runtime) networkName(projectID string) string { return r.opts.NetworkPrefix + projectID }

// previewNetworkName is the one network the project's previews share: it holds neither the project's database nor its apps.
// A preview that reads the database is also on previewDatabaseNetworkName, with the database and no other preview.
func (r *Runtime) previewNetworkName(projectID string) string {
	return r.opts.NetworkPrefix + previewNetworkSegment + projectID
}

func (r *Runtime) previewDatabaseNetworkName(projectID string) string {
	return r.opts.NetworkPrefix + previewDatabaseNetworkSegment + projectID
}

const previewDatabaseNetworkSegment = "pd-"

// previewNetworkSegment follows the network prefix in the name of every preview network.
const previewNetworkSegment = "pv-"

// appNetwork is the network the spec's containers run on.
func (r *Runtime) appNetwork(spec containerSpec) string {
	if spec.Preview {
		return r.previewNetworkName(spec.Project)
	}
	return r.networkName(spec.Project)
}

// volumeName is the claim the Kubernetes renderer names, under the volume prefix.
func (r *Runtime) volumeName(claim string) string { return r.opts.VolumePrefix + claim }

func (r *Runtime) diskVolume(appID string, generation int) string {
	return r.volumeName(k8s.AppDiskClaimName(appID, generation))
}

// appObjectAppName reverses k8s.AppObjectName, which the services pass as "name".
func appObjectAppName(name string) string { return strings.TrimPrefix(name, k8s.AppObjectName("")) }

// servingAppName is the app a workload's name stands for, on either slot.
func servingAppName(name string) string {
	if appName, green := strings.CutPrefix(name, k8s.AppSlotDeploymentName("", k8s.SlotGreen)); green {
		return appName
	}
	return appObjectAppName(name)
}

func labelFilter(pairs ...string) filters.Args {
	args := filters.NewArgs(filters.Arg("label", labelManaged+"=true"))
	for i := 0; i+1 < len(pairs); i += 2 {
		args.Add("label", pairs[i]+"="+pairs[i+1])
	}
	return args
}
