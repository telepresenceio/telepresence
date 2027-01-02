{{/*
Expand the name of the chart.
*/}}
{{- define "telepresence.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Traffic Manager deployment/service name - as of v2.20.3, must be "traffic-manager" to align with code base.
*/}}
{{- define "traffic-manager.name" -}}
{{- $name := default "traffic-manager" }}
{{- print $name }}
{{- end -}}

{{- /*
Name of the Service fronting the quic-forwarder Deployment (templates/quicforwarder.yaml
and templates/service.yaml); also the value of TUNNEL_QUIC_SERVICE_NAME
(templates/deployment.yaml) that tells the traffic-manager's QUIC endpoint discovery
(cmd/traffic/cmd/manager/quictunnel.Discovery) which Service to watch.
*/}}
{{- define "traffic-manager.quicServiceName" -}}
traffic-manager-quic
{{- end -}}

{{- /*
Name of the headless Service that governs the traffic-manager StatefulSet
(its spec.serviceName), giving pod ordinal 0 the stable identity a client
dials directly for pods/portforward.
*/}}
{{- define "traffic-manager.headlessServiceName" -}}
traffic-manager-headless
{{- end -}}

{{- /*
Name of the traffic-manager StatefulSet's sole pod. Hard-coded off
traffic-manager.name the same way, so it never varies with nameOverride or
the release name -- see the connect-role rule in clientRbac/connect.yaml
and docs/reference/rbac.md.
*/}}
{{- define "traffic-manager.podName" -}}
{{- printf "%s-0" (include "traffic-manager.name" $) }}
{{- end -}}

{{- /*
The Secret holding the external endpoint's TLS server certificate: the
user-supplied name, or the name the chart's cert-manager Certificate issues
into.
*/}}
{{- define "traffic-manager.externalTLSSecretName" -}}
{{- .Values.externalEndpoint.tls.secretName | default "traffic-manager-external-tls" }}
{{- end -}}

{{- /*
The grant a client must hold to be authorized: the value of
security.authorization.requiredGrant, defaulting to "any".
*/}}
{{- define "telepresence.requiredGrant" -}}
{{- .Values.security.authorization.requiredGrant | default "any" }}
{{- end -}}

{{- /*
Traffic Manager Namespace
*/}}
{{- define "traffic-manager.namespace" -}}
{{- if .Values.isCI }}
{{- print "ambassador" }}
{{- else }}
{{- printf "%s" .Release.Namespace }}
{{- end }}
{{- end -}}

{{- /*
traffic-manager.namespace-list extracts the list of namespace names from the namespaces variable.
For backward compatibility, it will also consider names from the deprecated managerRbac.namespaces.
It's an error if namespaces and managerRbac.namespaces both have values.
*/}}
{{- define "private.namespace-list" }}
  {{- $names := .Values.namespaces }}
  {{- if .Values.managerRbac.namespaces }}
    {{- if $names }}
      {{- fail "namespaces and managerRbac.namespaces are mutually exclusive" }}
    {{- end }}
    {{- $names = .Values.managerRbac.namespaces }}
  {{- end }}
  {{- range $names }}
    {{- if not (regexMatch `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$` .) }}
      {{- fail (printf "namespace %q is not a valid RFC 1123 namespace name" .) }}
    {{- end }}
  {{- else }}
    {{ $names = list }}
  {{- end }}
  {{- toJson (uniq ($names)) }}
{{- end }}

{{- define "private.namespaceSelector" }}
  {{- $labels := list }}
  {{- $matches := list }}
  {{- with .Values.namespaceSelector }}
    {{- with .matchLabels }}
      {{- $labels = . }}
    {{- end }}
    {{- with .matchExpressions }}
      {{- $matches = . }}
    {{- end }}
  {{- end }}
  {{- with fromJsonArray (include "private.namespace-list" $) }}
    {{- if (or $labels $matches) }}{{ fail "namespaces and namespaceSelector are mutually exclusive" }}{{ end }}
    {{- $matches = append $matches (dict "key" "kubernetes.io/metadata.name" "operator" "In" "values" .) }}
  {{- end }}
  {{- $selector := dict }}
  {{- with $labels }}
    {{- $selector = set $selector "matchLabels" . }}
  {{- end }}
  {{- with $matches }}
    {{- $selector = set $selector "matchExpressions" . }}
  {{- end }}
  {{- toJson $selector }}
{{- end }}

{{- /*
traffic-manager.namespaceSelector extracts the selector to use when selecting namespaces.

This selector will either include the namespaceSelector variable or include namespaces returned by the
private.namespace-list definition. It will fail if both of them have values.

The selector will default to the deprecated agentInjector.webhook.namespaceSelector when neither the namespaceSelector
nor the private.namespace-list definition has any value.

A selector can be dynamic or static. This in turn controls if telepresence is "cluster-wide" or "namespaced". A dynamic
selector requires cluster-wide access for the traffic-manager, and only a static selector can serve as base when
installing Role/RoleBinding pairs.

A selector is considered static if it meets the following conditions:
- The selector must have exactly one element in the `matchLabels` or the `matchExpression`
  list (if the element is in the `matchLabels` list, it is normalized into "key in [value]").
- The element must meet the following criteria:
  The `key` of the match expression must be "kubernetes.io/metadata.name".
  The `operator` of the match expression must be "In" (case sensitive).
  The `values` list of the match expression must contain at least one value.
*/}}
{{- define "traffic-manager.namespaceSelector" }}
  {{- $selector := mustFromJson (include "private.namespaceSelector" $) }}
  {{- $legacy := false }}
  {{- if not $selector }}
    {{- with .Values.agentInjector.webhook.namespaceSelector }}
      {{- $legacy = true }}
      {{- $selector = . }}
    {{- end }}
  {{- end }}
  {{- if not (or $legacy (fromJsonArray (include "traffic-manager.namespaces" $))) }}
    {{- /*Ensure that his dynamic selector rejects "kube-system" and "kube-node-lease" */}}
    {{- $mes := $selector.matchExpressions }}
    {{- if not $mes }}
      {{- $mes = list }}
    {{- end }}
    {{- $selector = set $selector "matchExpressions" (append $mes
      (dict "key" "kubernetes.io/metadata.name" "operator" "NotIn" "values" (list "kube-system" "kube-node-lease")))
    }}
  {{- end }}
  {{- toJson $selector }}
{{- end }}

{{- /*
traffic-manager.namespaced will yield the string "true" if the traffic-manager.namespaceSelector that is static.
*/}}
{{- define "traffic-manager.namespaced" }}
  {{- if fromJsonArray (include "traffic-manager.namespaces" $) }}
    {{- true }}
  {{- end }}
{{- end }}

{{- /*
traffic-manager.namespaces will return a list of namespaces, provided that the traffic-manager.namespaceSelector is static.
*/}}
{{- define "traffic-manager.namespaces" }}
  {{- $namespaces := list }}
  {{- with mustFromJson (include "private.namespaceSelector" $) }}
    {{- if and .matchExpressions (eq (len .matchExpressions) 1) (not .matchLabels) }}
      {{- with index .matchExpressions 0}}
        {{- if (and (eq .operator "In") (eq .key "kubernetes.io/metadata.name")) }}
          {{- $namespaces = .values }}
        {{- end }}
      {{- end }}
    {{- end }}
    {{- if and .matchLabels (eq (len .matchLabels) 1) (not .matchExpressions) }}
      {{- with get .matchLabels "kubernetes.io/metadata.name" }}
        {{- $namespaces = list . }}
      {{- end }}
    {{- end }}
  {{- end }}
  {{- toJson $namespaces }}
{{- end }}

{{- /*
Create chart name and version as used by the chart label.
*/}}
{{- define "telepresence.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- /*
Common labels
*/}}
{{- define "telepresence.labels" -}}
{{- $chartLabels := fromYaml (include "telepresence.selectorLabels" $) }}
{{- $chartLabels = merge $chartLabels (dict
  "helm.sh/chart" (include "telepresence.chart" $)
  "app.kubernetes.io/managed-by" .Release.Service
) }}
{{- if .Chart.AppVersion }}
{{- $chartLabels = merge $chartLabels (dict "app.kubernetes.io/version" .Chart.AppVersion) }}
{{- end }}
{{- /* This value is intentionally undocumented -- it's used by the telepresence binary to determine ownership of the release */}}
{{- if .Values.createdBy }}
{{- $chartLabels = merge $chartLabels (dict "app.kubernetes.io/created-by" .Values.createdBy) }}
{{- else }}
{{- $chartLabels = merge $chartLabels (dict "app.kubernetes.io/created-by" .Release.Service) }}
{{- end }}
{{- $labels := merge (deepCopy (.Values.labels | default dict)) $chartLabels }}
{{- toYaml $labels }}
{{- end }}

{{- /*
Selector labels
*/}}
{{- define "telepresence.selectorLabels" -}}
app: traffic-manager
telepresence: manager
{{- end }}

{{- /*
Selector labels for the quic-forwarder Deployment/Service.
*/}}
{{- define "telepresence.quicForwarderSelectorLabels" -}}
app: quic-forwarder
telepresence: quic-forwarder
{{- end }}

{{- /*
Client RBAC name suffix
*/}}
{{- define "telepresence.clientRbacName" -}}
{{ printf "%s-%s" (include "telepresence.name" $) (include "traffic-manager.namespace" $) }}
{{- end -}}

{{- /*
RBAC rules for workload kinds enabled via values.workloads.*.enabled
*/}}
{{- define "telepresence.managerWorkloadRules" -}}
{{- $workloadKinds := list
  (dict "key" "deployments" "resource" "deployments" "apiGroup" "apps" "defaultEnabled" true)
  (dict "key" "replicaSets" "resource" "replicasets" "apiGroup" "apps" "defaultEnabled" true)
  (dict "key" "statefulSets" "resource" "statefulsets" "apiGroup" "apps" "defaultEnabled" true)
  (dict "key" "argoRollouts" "resource" "rollouts" "apiGroup" "argoproj.io" "defaultEnabled" false)
}}
{{- range $workloadKinds }}
{{- if dig .key "enabled" .defaultEnabled $.Values.workloads }}
- apiGroups:
  - {{ .apiGroup | quote }}
  resources:
  - {{ .resource }}
  verbs:
  - get
  - list
  - watch
{{- if and $.Values.agentInjector.enabled (dig "patchWorkloads" true $.Values.managerRbac) }}
  - patch
{{- end }}
{{- end }}
{{- end }}
{{- if and
  (or (dig "deployments" "enabled" true $.Values.workloads) (dig "argoRollouts" "enabled" false $.Values.workloads))
  (not (dig "replicaSets" "enabled" true $.Values.workloads))
}}
- apiGroups:
  - "apps"
  resources:
  - replicasets
  verbs:
  - get
{{- end }}
{{- end }}

{{- /*
RBAC rules required to create an intercept in a namespace; excludes any rules that are always cluster wide.
The pods/portforward rule and the telepresence.io attachments rule are controlled by
security.authorization.requiredGrant: "portforward" keeps pods/portforward only, "telepresence"
replaces it with the attachments rule, and "any" (the default) renders both. The
telepresence.io logs/logs-yaml diagnostic grant is independent of the required grant and always renders.
The legacy pods get/list and pods/log get grants are gated by clientRbac.legacyAccess
(default true): a modern client resolves the manager by its known pod name and streams
logs via the StreamLogs RPC, so neither grant is mechanically required.
*/}}
{{- define "telepresence.clientRbacInterceptRules" -}}
{{- $requiredGrant := include "telepresence.requiredGrant" . }}
{{- $external := .Values.externalEndpoint.enabled }}
{{- if .Values.clientRbac.legacyAccess }}
{{- /* Legacy. Namespace access command completion experience and client-side gather-logs discovery. */}}
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["get","list"] {{- /* "list" is only necessary if the client should be able to gather the pod logs */}}
- apiGroups: [""]
  resources: ["pods/log"]
  verbs: ["get"]
{{- end }}
{{- /* Diagnostic grants for the traffic-manager's StreamLogs RPC: "logs" authorizes streaming a pod's log, "logs/yaml" authorizes pod-manifest inclusion. Always rendered, independent of the required grant. */}}
- apiGroups: ["telepresence.io"]
  resources: ["logs", "logs/yaml"]
  verbs: ["get"]
{{- if and (ne $requiredGrant "telepresence") (or (not $external) (eq $requiredGrant "portforward")) }}
{{- /*
Direct-agent-dial transport, and the legacy policy the manager's attachment
review falls back to. Withheld when the endpoint is external -- those clients
never port-forward -- except under the "portforward" required grant, where
possession of it is itself the attachment policy.
*/}}
- apiGroups: [""]
  resources: ["pods/portforward"]
  verbs: ["create"]
{{- end }}
{{- if ne $requiredGrant "portforward" }}
{{- /* Authorizes attaching to a workload: "create" for an intercept, "get" for an ingest */}}
- apiGroups: ["telepresence.io"]
  resources: ["attachments"]
  verbs: ["create", "get"]
{{- end }}
{{- if and .Values.clientRbac .Values.clientRbac.ruleExtras }}
{{ template "clientRbac-ruleExtras" . }}
{{- end }}
{{- end }}

{{- /*
telepresence.x509AuthEnabled yields the string "true" when the manager's x509
client-certificate auth listener (and its supporting kube-system RoleBinding)
should be enabled, or "" otherwise. x509 auth only ever takes effect under
security.authentication.mode "enforcing", and even then only when
security.authentication.x509.enabled (default true) is not set to false.
*/}}
{{- define "telepresence.x509AuthEnabled" }}
  {{- if and (eq .Values.security.authentication.mode "enforcing") .Values.security.authentication.x509.enabled }}
    {{- true }}
  {{- end }}
{{- end }}

{{- /*
telepresence.routeControllerEnabled yields the string "true" when the route
controller is enabled, or "" otherwise. When routeController.enabled is not
set, it is enabled for a local image registry.
*/}}
{{- define "telepresence.routeControllerEnabled" }}
  {{- if .Values.routeController }}
    {{- $localCluster := or (eq .Values.image.registry "local") (hasPrefix "localhost:" .Values.image.registry) }}
    {{- if ternary $localCluster .Values.routeController.enabled (kindIs "invalid" .Values.routeController.enabled) }}
      {{- true }}
    {{- end }}
  {{- end }}
{{- end }}

{{- /*
telepresence.hookPodSpecHead renders the pod-spec fields shared by the
pre-upgrade and pre-delete hook Jobs: the optional serviceAccountName, the
pod securityContext (hooks.podSecurityContext), restartPolicy and the
optional imagePullSecrets (hooks.curl.imagePullSecrets). serviceAccountName
and restartPolicy are per-hook, so they're passed in rather than read from
Values.
Call with (dict "root" $ "serviceAccountName" "..." "restartPolicy" "...").
*/}}
{{- define "telepresence.hookPodSpecHead" -}}
{{- include "private.hookPodSpecHead" . | trimPrefix "\n" -}}
{{- end -}}

{{- define "private.hookPodSpecHead" -}}
{{- with .serviceAccountName }}
serviceAccountName: {{ . }}
{{- end }}
securityContext:
  {{- toYaml .root.Values.hooks.podSecurityContext | nindent 2 }}
restartPolicy: {{ .restartPolicy }}
{{- with .root.Values.hooks.curl.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{- /*
telepresence.hookContainerHead renders the container fields shared by the
pre-upgrade and pre-delete hook Jobs: the securityContext (falling back from
hooks.securityContext to the top-level securityContext) and the hooks.curl
image/imagePullPolicy. Call with the root context.
*/}}
{{- define "telepresence.hookContainerHead" -}}
securityContext:
  {{- if .Values.hooks.securityContext }}
  {{- toYaml .Values.hooks.securityContext | nindent 2 }}
  {{- else }}
  {{- toYaml .Values.securityContext | nindent 2 }}
  {{- end }}
image: "{{ .Values.hooks.curl.registry }}/{{ .Values.hooks.curl.image }}:{{ .Values.hooks.curl.tag }}"
imagePullPolicy: {{ .Values.hooks.curl.pullPolicy }}
{{- end -}}

{{- /*
telepresence.hookResources renders the hooks.resources block shared by the
pre-upgrade and pre-delete hook Jobs. Call with the root context.
*/}}
{{- define "telepresence.hookResources" -}}
resources:
  {{- toYaml .Values.hooks.resources | nindent 2 }}
{{- end -}}

{{- /*
telepresence.hookSchedulingTail renders the schedulerName/nodeSelector/
affinity/tolerations tail shared by the pre-upgrade and pre-delete hook Job
pod specs. Call with the root context.
*/}}
{{- define "telepresence.hookSchedulingTail" -}}
{{- include "private.hookSchedulingTail" . | trimPrefix "\n" -}}
{{- end -}}

{{- define "private.hookSchedulingTail" -}}
{{- with .Values.schedulerName }}
schedulerName: {{ . }}
{{- end }}
{{- with .Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{/*
Kubernetes version
*/}}
{{- define "kube.version.major" }}
{{- $version := regexFind "^[0-9]+" .Capabilities.KubeVersion.Major -}}
{{- printf "%s" $version -}}
{{- end -}}

{{- define "kube.version.minor" }}
{{- $version := regexFind "^[0-9]+" .Capabilities.KubeVersion.Minor -}}
{{- printf "%s" $version -}}
{{- end -}}
