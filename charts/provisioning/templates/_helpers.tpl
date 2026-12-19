{{- /*
Whether clients can reach the serverless waker: "cilium" when the cluster serves cilium.io/v2/CiliumNetworkPolicy
(helm .Capabilities), else empty. There is no value for it: the cluster decides. Provisioning is told the same
(SERVERLESS_WAKER_INGRESS), so it never puts a database to sleep behind a waker nobody can reach.
*/ -}}
{{- define "provisioning.wakerIngress" -}}
{{- if .Capabilities.APIVersions.Has "cilium.io/v2/CiliumNetworkPolicy" -}}cilium
{{- end -}}
{{- end -}}

{{/*
The admin console's source allow-list, normalised to "a, b", or empty when unset.
It fences the console on an install without Cloudflare Access, and sits on top of
Access when both are set. A catch-all is refused because it would fence nothing.
*/}}
{{- define "provisioning.adminAllowCidrs" -}}
{{- $raw := .Values.adminConsole.allowCidrs -}}
{{- if $raw -}}
{{- $cidrs := list -}}
{{- range splitList "," $raw }}
{{- $cidr := trim . }}
{{- if not (regexMatch "^[0-9A-Fa-f.:]+(/[0-9]{1,3})?$" $cidr) }}
{{- fail (printf "adminConsole.allowCidrs entry %q is not an address or CIDR" $cidr) }}
{{- end }}
{{- if has $cidr (list "0.0.0.0/0" "::/0") }}
{{- fail (printf "adminConsole.allowCidrs must not contain %s: it would open the console to everyone" $cidr) }}
{{- end }}
{{- $cidrs = append $cidrs $cidr }}
{{- end }}
{{- join ", " $cidrs -}}
{{- end -}}
{{- end }}
