{{/* Every template takes a dict with "root" (the chart's $) and "name". */}}

{{- define "moduverdan-lib.selector" -}}
app.kubernetes.io/name: {{ .name }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
{{- end }}

{{- define "moduverdan-lib.labels" -}}
{{ include "moduverdan-lib.selector" . }}
app.kubernetes.io/component: {{ default .name .component }}
app.kubernetes.io/part-of: {{ required "global.appName must be set" .root.Values.global.appName }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
moduverdan.io/tier: {{ default "platform" .tier }}
{{- end }}

{{/*
Public host for a role ("app", "identity" or "modules"): an explicit global.hosts.<role>, otherwise
<prefix>.<global.domain>. No host name is built in; one of the two must be configured.
*/}}
{{- define "moduverdan-lib.host" -}}
{{- $global := .root.Values.global -}}
{{- $explicit := index (default dict $global.hosts) .role -}}
{{- if $explicit -}}
{{- $explicit -}}
{{- else -}}
{{- $prefix := index (dict "app" "app" "identity" "id" "modules" "mod") .role -}}
{{- printf "%s.%s" $prefix (required "global.domain (or global.hosts.<role>) must be set" $global.domain) -}}
{{- end -}}
{{- end }}

{{/* Image reference: <registry>/<name> pinned by digest when given, otherwise by tag (default: appVersion). */}}
{{- define "moduverdan-lib.image" -}}
{{- $registry := required "global.imageRegistry must be set" .root.Values.global.imageRegistry -}}
{{- if .image.digest -}}
{{- printf "%s/%s@%s" $registry .image.name .image.digest -}}
{{- else -}}
{{- printf "%s/%s:%s" $registry .image.name (default .root.Chart.AppVersion .image.tag) -}}
{{- end -}}
{{- end }}

{{/* Namespaces are configuration, never spelled out in a template. */}}
{{- define "moduverdan-lib.platformNamespace" -}}
{{- required "global.platformNamespace must be set" .Values.global.platformNamespace -}}
{{- end }}
{{- define "moduverdan-lib.modulesNamespace" -}}
{{- required "global.modulesNamespace must be set" .Values.global.modulesNamespace -}}
{{- end }}

{{/*
A hardened Deployment, Service and ServiceAccount with a PodDisruptionBudget and optional HPA.
Arguments: root, name, tier, port, uid, values (the chart's workload values), and the rendered YAML
fragments env, volumes and volumeMounts (all optional). externalScaling (optional bool) leaves the replica
count to an external scaler such as KEDA. No pod ever receives a Kubernetes API token.
*/}}
{{- define "moduverdan-lib.workload" -}}
{{- $v := .values -}}
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ .name }}
  labels: {{- include "moduverdan-lib.labels" . | nindent 4 }}
automountServiceAccountToken: false
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .name }}
  labels: {{- include "moduverdan-lib.labels" . | nindent 4 }}
spec:
  {{- if not (or $v.autoscaling.enabled .externalScaling) }}
  replicas: {{ $v.replicaCount }}
  {{- end }}
  revisionHistoryLimit: 3
  selector:
    matchLabels: {{- include "moduverdan-lib.selector" . | nindent 6 }}
  strategy:
    type: RollingUpdate
    rollingUpdate:
      maxUnavailable: 0
      maxSurge: 1
  template:
    metadata:
      labels: {{- include "moduverdan-lib.labels" . | nindent 8 }}
      {{- with .podAnnotations }}
      annotations: {{- toYaml . | nindent 8 }}
      {{- end }}
    spec:
      serviceAccountName: {{ .name }}
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        runAsUser: {{ .uid }}
        runAsGroup: {{ .uid }}
        fsGroup: {{ .uid }}
        seccompProfile:
          type: RuntimeDefault
      # Spread replicas over nodes and zones; the scheduler decides where, nothing names a node.
      # Zones come from the moduverdan.io/zone node label (see docs/architecture/node-manager.md).
      topologySpreadConstraints:
        - maxSkew: 1
          topologyKey: kubernetes.io/hostname
          whenUnsatisfiable: ScheduleAnyway
          labelSelector:
            matchLabels: {{- include "moduverdan-lib.selector" . | nindent 14 }}
        - maxSkew: 1
          topologyKey: moduverdan.io/zone
          whenUnsatisfiable: ScheduleAnyway
          labelSelector:
            matchLabels: {{- include "moduverdan-lib.selector" . | nindent 14 }}
      {{- with $v.nodeSelector }}
      nodeSelector: {{- toYaml . | nindent 8 }}
      {{- end }}
      containers:
        - name: {{ .name }}
          image: {{ include "moduverdan-lib.image" (dict "root" .root "image" $v.image) }}
          imagePullPolicy: {{ default "IfNotPresent" $v.image.pullPolicy }}
          ports:
            - name: http
              containerPort: {{ .port }}
          {{- if .env }}
          env: {{- .env | nindent 12 }}
          {{- end }}
          resources: {{- toYaml $v.resources | nindent 12 }}
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop: [ALL]
          readinessProbe:
            httpGet:
              path: {{ default "/healthz" .readyPath }}
              port: http
            periodSeconds: 5
            timeoutSeconds: 3
            failureThreshold: 3
          livenessProbe:
            httpGet:
              path: {{ default "/healthz" .healthPath }}
              port: http
            initialDelaySeconds: 10
            periodSeconds: 10
            timeoutSeconds: 3
            failureThreshold: 6
          volumeMounts:
            - name: tmp
              mountPath: /tmp
            {{- if .volumeMounts }}
            {{- .volumeMounts | nindent 12 }}
            {{- end }}
      volumes:
        - name: tmp
          emptyDir:
            sizeLimit: 64Mi
        {{- if .volumes }}
        {{- .volumes | nindent 8 }}
        {{- end }}
---
apiVersion: v1
kind: Service
metadata:
  name: {{ .name }}
  labels: {{- include "moduverdan-lib.labels" . | nindent 4 }}
spec:
  selector: {{- include "moduverdan-lib.selector" . | nindent 4 }}
  ports:
    - name: http
      port: {{ .port }}
      targetPort: http
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ .name }}
  labels: {{- include "moduverdan-lib.labels" . | nindent 4 }}
spec:
  {{- if or $v.autoscaling.enabled (gt (int $v.replicaCount) 1) }}
  minAvailable: 1
  {{- else }}
  # A single replica could never be drained with minAvailable: 1; allow its eviction explicitly.
  maxUnavailable: 1
  {{- end }}
  selector:
    matchLabels: {{- include "moduverdan-lib.selector" . | nindent 6 }}
{{- if $v.autoscaling.enabled }}
---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: {{ .name }}
  labels: {{- include "moduverdan-lib.labels" . | nindent 4 }}
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: {{ .name }}
  minReplicas: {{ $v.autoscaling.minReplicas }}
  maxReplicas: {{ $v.autoscaling.maxReplicas }}
  metrics:
    - type: Resource
      resource:
        name: cpu
        target:
          type: Utilization
          averageUtilization: {{ $v.autoscaling.targetCPUUtilizationPercentage }}
{{- end }}
{{- end }}

{{/* Egress rule that lets a pod resolve names through the cluster DNS. */}}
{{- define "moduverdan-lib.dnsEgress" -}}
- to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: kube-system
      podSelector:
        matchLabels:
          k8s-app: kube-dns
  ports:
    - {protocol: UDP, port: 53}
    - {protocol: TCP, port: 53}
{{- end }}

{{/* Peer selector for the ingress controller's pods (used in NetworkPolicy from/to lists). */}}
{{- define "moduverdan-lib.ingressController" -}}
namespaceSelector:
  matchLabels:
    kubernetes.io/metadata.name: {{ required "global.ingress.controllerNamespace must be set" .Values.global.ingress.controllerNamespace }}
podSelector:
  matchLabels:
    app.kubernetes.io/name: traefik
{{- end }}
