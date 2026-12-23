{{- /*
How clients reach the serverless waker: "cilium" when serverless.enabled is true and the cluster serves
cilium.io/v2/CiliumNetworkPolicy (helm .Capabilities), else empty and serverless is off: no waker, no warm pool and
none of their rights. A missing serverless block (helm upgrade --reuse-values) is off. Provisioning is told the same
(SERVERLESS_WAKER_INGRESS), so it never puts a database to sleep behind a waker nobody can reach.
*/ -}}
{{- define "provisioning.wakerIngress" -}}
{{- if and (.Values.serverless).enabled (.Capabilities.APIVersions.Has "cilium.io/v2/CiliumNetworkPolicy") -}}cilium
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
