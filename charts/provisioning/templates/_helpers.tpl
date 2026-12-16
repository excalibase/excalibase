{{- /*
Whether clients can reach the serverless waker: "cilium" when the cluster serves cilium.io/v2/CiliumNetworkPolicy
(helm .Capabilities), else empty. There is no value for it: the cluster decides. Provisioning is told the same
(SERVERLESS_WAKER_INGRESS), so it never puts a database to sleep behind a waker nobody can reach.
*/ -}}
{{- define "provisioning.wakerIngress" -}}
{{- if .Capabilities.APIVersions.Has "cilium.io/v2/CiliumNetworkPolicy" -}}cilium
{{- end -}}
{{- end -}}
