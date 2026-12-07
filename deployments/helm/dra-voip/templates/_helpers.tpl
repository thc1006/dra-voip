{{/* The namespace of every namespaced object of the release. */}}
{{- define "dra-voip.namespace" -}}
{{- if ne .Release.Namespace "dra-voip-system" -}}
{{- fail (printf "install dra-voip into namespace dra-voip-system, not %s" .Release.Namespace) -}}
{{- end -}}
{{- .Release.Namespace -}}
{{- end -}}

{{/* An image by digest: include "dra-voip.image" (list $ "node"). */}}
{{- define "dra-voip.image" -}}
{{- $name := index . 1 -}}
{{- $ref := index (index . 0).Values.images $name -}}
{{- if not (regexMatch "^[^@]+@sha256:[0-9a-f]{64}$" $ref) -}}
{{- fail (printf "images.%s must be NAME@sha256:<64 hex>, not %q" $name $ref) -}}
{{- end -}}
{{- $ref -}}
{{- end -}}

{{/* The --witness-source of dra-voip-node and voip-controller. */}}
{{- define "dra-voip.witnessSource" -}}
{{- $s := .Values.witness.source -}}
{{- if not (has $s (list "kamailio" "none")) -}}
{{- fail (printf "witness.source must be kamailio or none, not %q" $s) -}}
{{- end -}}
{{- $s -}}
{{- end -}}
