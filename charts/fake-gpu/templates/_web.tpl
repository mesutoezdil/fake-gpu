{{/*
A web server with one replica, its settings from a ConfigMap and scratch space
for its data: Deployment and Service of Prometheus and of Grafana.
Takes a dict: name, namespace, user, port, ready (path of the probe), values
(image and resources), config (a volume), configPath, dataPath, stamp (what a
restart depends on), and optionally args, env, nodePort and secrets (imagePullSecrets).
*/}}
{{- define "fake-gpu.web" -}}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .name }}
  namespace: {{ .namespace }}
spec:
  selector: {matchLabels: {app.kubernetes.io/name: {{ .name }}}}
  template:
    metadata:
      labels: {app.kubernetes.io/name: {{ .name }}}
      annotations: {checksum/config: {{ sha256sum .stamp }}}
    spec:
      automountServiceAccountToken: false
      {{- with .secrets }}
      imagePullSecrets: {{- toYaml . | nindent 8 }}
      {{- end }}
      securityContext: {runAsNonRoot: true, runAsUser: {{ .user }}, runAsGroup: {{ .user }}, fsGroup: {{ .user }}}
      containers:
        - name: server
          image: {{ .values.image }}
          {{- with .args }}
          args: {{- toYaml . | nindent 12 }}
          {{- end }}
          {{- with .env }}
          env: {{- toYaml . | nindent 12 }}
          {{- end }}
          ports: [{name: web, containerPort: {{ .port }}}]
          readinessProbe: {httpGet: {path: {{ .ready }}, port: web}}
          resources: {{- toYaml .values.resources | nindent 12 }}
          volumeMounts:
            - {name: settings, mountPath: {{ .configPath }}, readOnly: true}
            - {name: scratch, mountPath: {{ .dataPath }}}
      volumes:
        - name: settings
          configMap: {{- toYaml .config | nindent 12 }}
        - {name: scratch, emptyDir: {}}
---
apiVersion: v1
kind: Service
metadata:
  name: {{ .name }}
  namespace: {{ .namespace }}
spec:
  type: {{ ternary "NodePort" "ClusterIP" (hasKey . "nodePort") }}
  selector: {app.kubernetes.io/name: {{ .name }}}
  ports:
    - {name: web, port: {{ .port }}, targetPort: web{{ with .nodePort }}, nodePort: {{ . }}{{ end }}}
{{- end }}
