{{- /*
Whether clients can reach the serverless waker: "cilium" when waker.ciliumPolicy is true, else empty.
It is never inferred from the cluster's API list: the CRDs can outlive the CNI, and then nothing
enforces the policy. waker.ciliumPolicy must match the running CNI. Provisioning is told the same
(SERVERLESS_WAKER_INGRESS), so it never puts a database to sleep behind a waker nobody can reach.
*/ -}}
{{- define "provisioning.wakerIngress" -}}
{{- if eq (toString .Values.waker.ciliumPolicy) "true" -}}cilium
{{- end -}}
{{- end -}}

{{- /* "true" while FEATURE_BEHAVIOURREVIEW is on, else empty. */ -}}
{{- define "provisioning.behaviourReviewOn" -}}
{{- if eq (toString (default "" .Values.env.FEATURE_BEHAVIOURREVIEW)) "true" -}}true{{- end -}}
{{- end -}}

{{- /* The Secret holding TRIAGE_OWNER_REF_KEY: the operator's, or the one this chart generates. */ -}}
{{- define "provisioning.triageOwnerRefSecret" -}}
{{- default (printf "%s-triage-owner-ref" .Release.Name) .Values.triageOwnerRef.existingSecret -}}
{{- end -}}

{{- define "provisioning.triageOwnerRefKey" -}}
{{- if .Values.triageOwnerRef.existingSecret -}}{{ .Values.triageOwnerRef.existingSecretKey | default "key" }}{{- else -}}key{{- end -}}
{{- end -}}
