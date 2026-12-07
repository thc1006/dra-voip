{{/* The namespace of every namespaced object of the release. */}}
{{- define "dra-voip.namespace" -}}
{{- if ne .Release.Namespace "dra-voip-system" -}}
{{- fail (printf "install dra-voip into namespace dra-voip-system, not %s" .Release.Namespace) -}}
{{- end -}}
{{- .Release.Namespace -}}
{{- end -}}
