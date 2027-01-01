package k8s

import (
	"path"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	// databaseCAKey holds the authorities in the app's env Secret; no variable can have this name.
	databaseCAKey    = "excalibase-db-ca.crt"
	databaseCAVolume = "excalibase"
	databaseCADir    = "/.excalibase"
	databaseCAFile   = "db-ca.crt"
	// nodeExtraCAs names a file of authorities that Node.js, and Deno, trust beside their own.
	nodeExtraCAs = "NODE_EXTRA_CA_CERTS"
)

// DatabaseCAResolver is a Resolver that also knows who signed the databases' server certificates.
type DatabaseCAResolver interface {
	// DatabaseCAs are the certificates (PEM, no key) of the authorities of the named databases, once each;
	// an empty name is the project's own database. Empty when none of them has an authority to trust.
	DatabaseCAs(projectID string, databases []string) ([]byte, error)
}

// DatabaseCAOptions asks for the authorities of the app's databases in its container, so that a client
// that checks the server's certificate can connect.
type DatabaseCAOptions struct {
	// ImageEnv are the names of the variables the image sets itself.
	ImageEnv []string
	// Optional renders the app without the file when the authorities cannot be read at the second try either.
	Optional bool
}

// addDatabaseCA puts the authorities in the env Secret and points Node.js at the file; true when there is one to mount.
func (r *envRenderer) addDatabaseCA(env []corev1.EnvVar, opts AppRenderOptions) ([]corev1.EnvVar, bool, error) {
	resolver, ok := r.resolver.(DatabaseCAResolver)
	databases := databasesOf(r.app)
	if !ok || opts.DatabaseCA == nil || len(databases) == 0 || slices.ContainsFunc(opts.ImageVolumes, underDatabaseCADir) {
		return env, false, nil
	}
	authorities, err := resolver.DatabaseCAs(r.app.ProjectID, databases)
	if err != nil && opts.DatabaseCA.Optional {
		// Without the file the workload differs from the one that serves, and its copies would be replaced.
		authorities, err = resolver.DatabaseCAs(r.app.ProjectID, databases)
	}
	if err != nil && !opts.DatabaseCA.Optional {
		return nil, false, refuseVariable(err, "read the certificate authority of the app's database")
	}
	if err != nil || len(authorities) == 0 {
		return env, false, nil
	}
	r.secretData[databaseCAKey] = authorities
	own := slices.ContainsFunc(env, func(v corev1.EnvVar) bool { return v.Name == nodeExtraCAs })
	if !own && !slices.Contains(opts.DatabaseCA.ImageEnv, nodeExtraCAs) {
		env = append(env, corev1.EnvVar{Name: nodeExtraCAs, Value: path.Join(databaseCADir, databaseCAFile)})
	}
	return env, true, nil
}

// underDatabaseCADir is true for an image's VOLUME that would be mounted over the file.
func underDatabaseCADir(volume string) bool {
	cleaned := path.Clean("/" + volume)
	return cleaned == databaseCADir || strings.HasPrefix(cleaned, databaseCADir+"/")
}

// databasesOf are the databases the app's variables name, once each, and the project's own for a preview that reads it:
// the preview's address is a secret of its own, not a reference.
func databasesOf(app *apphost.App) []string {
	names := []string{}
	if app.PreviewOf != "" && app.PreviewDatabase {
		names = append(names, "")
	}
	for _, reference := range app.Resolutions() {
		if reference.Target.SourceKind == apphost.SourceDatabase && !slices.Contains(names, reference.Target.SourceName) {
			names = append(names, reference.Target.SourceName)
		}
	}
	return names
}

// mountDatabaseCA mounts that one key of the env Secret. It is optional: without the key the pod still starts,
// and the app runs as it would without the file.
func mountDatabaseCA(pod *corev1.PodSpec, secretName string) {
	optional, mode := true, int32(0o444)
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: databaseCAVolume, VolumeSource: corev1.VolumeSource{
		Secret: &corev1.SecretVolumeSource{SecretName: secretName, Optional: &optional, DefaultMode: &mode,
			Items: []corev1.KeyToPath{{Key: databaseCAKey, Path: databaseCAFile}}},
	}})
	pod.Containers[0].VolumeMounts = append(pod.Containers[0].VolumeMounts,
		corev1.VolumeMount{Name: databaseCAVolume, MountPath: databaseCADir, ReadOnly: true})
}

// renamePodSecret points everything in the pod that reads the Secret from at the one named to: variables and files.
func renamePodSecret(pod *corev1.PodSpec, from, to string) {
	for c := range pod.Containers {
		env := pod.Containers[c].Env
		for i := range env {
			if ref := env[i].ValueFrom; ref != nil && ref.SecretKeyRef != nil && ref.SecretKeyRef.Name == from {
				ref.SecretKeyRef.Name = to
			}
		}
	}
	for i := range pod.Volumes {
		if secret := pod.Volumes[i].Secret; secret != nil && secret.SecretName == from {
			secret.SecretName = to
		}
	}
}
