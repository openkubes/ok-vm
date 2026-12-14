{{- define "ok-vm.name" -}}
{{- printf "%s-ok-vm" .Release.Name -}}
{{- end -}}
{{- define "ok-vm.policy" -}}
{{- printf "ok-vm-%s" (printf "%s/%s" .Release.Namespace .Release.Name | sha256sum | trunc 16) -}}
{{- end -}}
{{- define "ok-vm.selector" -}}
app.kubernetes.io/name: ok-vm
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
