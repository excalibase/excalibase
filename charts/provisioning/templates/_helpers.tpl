{{- /*
How clients reach the serverless waker, "cilium" or "cidrs"; empty when no way is named.
Provisioning is told the same (SERVERLESS_WAKER_INGRESS), so it never puts a database to sleep
behind a waker nobody can reach.
*/ -}}
{{- define "provisioning.wakerIngress" -}}
{{- if or .Values.waker.ciliumPolicy (.Capabilities.APIVersions.Has "cilium.io/v2") -}}cilium
{{- else if .Values.waker.allowedSourceCIDRs -}}cidrs
{{- end -}}
{{- end -}}
