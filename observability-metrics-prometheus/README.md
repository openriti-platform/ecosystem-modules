# Observability Metrics Module with Prometheus

[![Codecov](https://codecov.io/gh/openriti-platform/ecosystem-modules/branch/main/graph/badge.svg?flag=observability-metrics-prometheus)](https://app.codecov.io/gh/openriti-platform/ecosystem-modules?flags%5B0%5D=observability-metrics-prometheus)

This module collects and stores metrics using [Prometheus](https://prometheus.io).

## Prerequisites

- [OpenRiti](https://openriti.dev) must be installed with the **observability plane** enabled for this module to work.

## Installation

### Installation modes

This chart supports three `global.installationMode` values:

- **`singleCluster`**: Deploy everything (full Prometheus stack + Metrics Adapter) into a single cluster (use when the dataplane and observability plane are in the same cluster).
- **`multiClusterReceiver`**: Deploy the full Prometheus stack as a central receiver in the observability plane cluster. Exposes a remote write endpoint that exporter clusters push metrics to.
- **`multiClusterExporter`**: Deploy a PrometheusAgent in each dataplane cluster. Scrapes metrics locally and remote-writes them to the central receiver.

### Single-cluster topology

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --create-namespace \
  --namespace openriti-observability-plane \
  --version 0.11.0
```

### Multi-cluster topology

#### 1) Install the receiver (observability plane cluster)

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --create-namespace \
  --namespace openriti-observability-plane \
  --version 0.11.0 \
  --set global.installationMode="multiClusterReceiver" \
  --set-json 'prometheusCustomizations.http.hostnames=["prometheus.observability.example.com"]'
```

#### 2) Install an exporter (each dataplane cluster)

Set `prometheusCustomizations.http.observabilityPlaneUrl` to the receiver endpoint. The `Host` header is derived automatically from the URL hostname, so ensure the URL uses the hostname that the gateway routes on.

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --create-namespace \
  --namespace openriti-observability-plane \
  --version 0.11.0 \
  --set global.installationMode="multiClusterExporter" \
  --set prometheusCustomizations.http.observabilityPlaneUrl=http://prometheus.observability.example.com:9091/api/v1/write \
  --set kube-prometheus-stack.prometheus.enabled=false \
  --set kube-prometheus-stack.alertmanager.enabled=false
```

> **Note:** If the observability plane gateway uses self-signed certificates, remote write will fail with `x509: certificate signed by unknown authority`. Either verify the certificate against its CA with `prometheusCustomizations.remoteWrite.tlsConfig` (below), or add `--set prometheusCustomizations.remoteWrite.tlsInsecureSkipVerify=true` to skip TLS verification.

To verify the receiver against a private CA, put the CA in a Secret in the exporter's namespace and reference it from `tlsConfig`. The block is passed as-is to the PrometheusAgent's remote write entry, so the operator's other TLS fields (`cert`, `keySecret` for client certificates, `serverName`) work too. The operator mounts the referenced Secrets into the agent pod.

```bash
kubectl -n openriti-observability-plane create secret generic telemetry-ca --from-file=ca.crt
```

```yaml
prometheusCustomizations:
  remoteWrite:
    tlsConfig:
      ca:
        secret:
          name: telemetry-ca
          key: ca.crt
      serverName: prometheus.observability.example.com
```

#### Exporter configuration options

| Option                                                       | Default    | Description                                                                           |
| ------------------------------------------------------------ | ---------- | ------------------------------------------------------------------------------------- |
| `prometheusCustomizations.http.observabilityPlaneUrl`        | (required) | Central receiver URL for remote write. The URL hostname is used as the `Host` header. |
| `prometheusCustomizations.remoteWrite.tlsInsecureSkipVerify` | `false`    | Skip TLS certificate verification for self-signed certs on the receiver.              |
| `prometheusCustomizations.remoteWrite.tlsConfig`             | `{}`       | TLS settings for the remote write entry (`ca`, `cert`, `keySecret`, `serverName`, `insecureSkipVerify`), passed as-is to the PrometheusAgent. |
| `prometheusCustomizations.agent.image`                       | `quay.io/prometheus/prometheus:v3.15.1-distroless` | Image for the PrometheusAgent. Empty falls back to the operator's compiled-in default. |

### Using VictoriaMetrics instead of the bundled Prometheus

The adapter can read metrics from [VictoriaMetrics](https://docs.victoriametrics.com/victoriametrics/) instead, with the bundled Prometheus turned off.

If you're switching an existing installation, alert rules carry over but stored metrics and Alertmanager silences don't. The old data volumes are kept, see [Removing the data volumes](#removing-the-data-volumes). CPU and HTTP metrics can read a few percent differently, because VictoriaMetrics [calculates `rate()` and `increase()` differently](https://docs.victoriametrics.com/victoriametrics/metricsql/), so check CPU alerts with tight thresholds.

#### 1) Install the Prometheus operator CRDs

Skip this step if you're switching an existing installation, which already has them.

The adapter stores alert rules as `PrometheusRule` resources, and modules such as [finops-opencost](../finops-opencost) add `ServiceMonitor` resources. The VictoriaMetrics operator converts both to its own resources, but [doesn't ship the CRDs](https://docs.victoriametrics.com/operator/integrations/prometheus/). The `helm` field manager lets Helm take them over if you switch back to the bundled Prometheus.

```bash
kubectl apply --server-side --field-manager=helm \
  -f https://raw.githubusercontent.com/prometheus-operator/prometheus-operator/v0.96.0/example/prometheus-operator-crd/monitoring.coreos.com_prometheusrules.yaml \
  -f https://raw.githubusercontent.com/prometheus-operator/prometheus-operator/v0.96.0/example/prometheus-operator-crd/monitoring.coreos.com_servicemonitors.yaml
```

#### 2) Install VictoriaMetrics

Save these values as `victoria-metrics-values.yaml`:

```yaml
nameOverride: vmks

victoria-metrics-operator:
  operator:
    # Without this, alert rules deleted in OpenRiti keep firing.
    enable_converter_ownership: true
  resources:
    limits:
      cpu: 120m
      memory: 320Mi
    requests:
      cpu: 80m
      memory: 120Mi

vmsingle:
  spec:
    # There is no size limit, so size the volume (20Gi by default) for this period.
    retentionPeriod: 10d

kube-state-metrics:
  collectors:
    - pods
  # The adapter finds a component's pods by these labels.
  metricLabelsAllowlist:
    - pods=[openriti.dev/component-uid,openriti.dev/project-uid,openriti.dev/environment-uid,openriti.dev/release-line-uid,openriti.dev/release-line-component-uid,openriti.dev/resource-uid,openriti.dev/namespace,openriti.dev/component,openriti.dev/project,openriti.dev/environment,openriti.dev/resource]

alertmanager:
  spec:
    # Keeps silences and the notification log across restarts.
    storage:
      volumeClaimTemplate:
        spec:
          accessModes:
            - ReadWriteOnce
          resources:
            requests:
              storage: 1Gi
  config:
    route:
      receiver: blackhole
      routes:
        - receiver: openriti-alerts
          matchers:
            - openriti_alert = "true"
          group_by: ["alertname"]
          group_wait: 30s
          group_interval: 5m
          repeat_interval: 12h
    receivers:
      - name: blackhole
      - name: openriti-alerts
        webhook_configs:
          - url: http://metrics-adapter:9099/api/v1alpha1/alerts/webhook
            send_resolved: false

# OpenRiti doesn't use the rest of the stack, and the bundled setup leaves it out too.
grafana:
  enabled: false
prometheus-node-exporter:
  enabled: false
syncJob: # default rules and dashboards
  enabled: false
kubeApiServer:
  enabled: false
kubeControllerManager:
  enabled: false
kubeScheduler:
  enabled: false
kubeEtcd:
  enabled: false
coreDns:
  enabled: false
```

Install the [VictoriaMetrics K8s Stack](https://docs.victoriametrics.com/helm/victoria-metrics-k8s-stack/) in the observability plane namespace. The default network policy there only accepts traffic from the same namespace, so Alertmanager couldn't reach the adapter from another one.

```bash
helm repo add vm https://victoriametrics.github.io/helm-charts/
helm upgrade --install vmks vm/victoria-metrics-k8s-stack \
  --create-namespace \
  --namespace openriti-observability-plane \
  --version 0.102.0 \
  --values victoria-metrics-values.yaml
```

If this fails with `no matches for kind "VMAgent"`, run it again. Kubernetes was still registering the new resource types.

#### 3) Install this module without the bundled Prometheus

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --create-namespace \
  --namespace openriti-observability-plane \
  --version 0.11.0 \
  --reset-then-reuse-values \
  --set kube-prometheus-stack.enabled=false \
  --set adapter.prometheusAddress=http://vmsingle-vmks:8428
```

#### Receiving metrics from other clusters

Install the exporters as in [Multi-cluster topology](#multi-cluster-topology). The `multiClusterReceiver` mode only routes to the bundled Prometheus, so use `--set global.installationMode=singleCluster` in step 3, and let VictoriaMetrics receive the metrics by adding a route to its values:

```yaml
vmsingle:
  route:
    enabled: true
    parentRefs:
      - name: gateway-default
    hostnames:
      - prometheus.observability.example.com
    matches:
      - path:
          type: Exact
          value: /api/v1/write
```

#### Cost data and budget alerts

These need [finops-opencost](../finops-opencost), which reads from the bundled Prometheus by default. Point it at VictoriaMetrics by adding these flags to its install command:

```bash
  --set opencost.opencost.prometheus.internal.serviceName=vmsingle-vmks \
  --set opencost.opencost.prometheus.internal.port=8428
```

#### Using the cluster version

The [cluster version](https://docs.victoriametrics.com/victoriametrics/cluster-victoriametrics/) runs VictoriaMetrics as several pods and keeps two copies of the data by default. Follow the steps above with these changes. The `0` in the paths is the default tenant.

In step 2, replace the `vmsingle` block with:

```yaml
vmsingle:
  enabled: false

vmcluster:
  enabled: true
  spec:
    # There is no size limit, so size the vmstorage volumes (10Gi each by default) for this period.
    retentionPeriod: 10d
```

In step 3, use this address:

```bash
  --set adapter.prometheusAddress=http://vmselect-vmks:8481/select/0/prometheus
```

To receive metrics from other clusters, use this route, and end the exporters' `observabilityPlaneUrl` with `/insert/0/prometheus/api/v1/write`:

```yaml
vmcluster:
  route:
    insert:
      enabled: true
      parentRefs:
        - name: gateway-default
      hostnames:
        - prometheus.observability.example.com
      matches:
        - path:
            type: Exact
            value: /insert/0/prometheus/api/v1/write
```

For finops-opencost, use these flags:

```bash
  --set opencost.opencost.prometheus.internal.serviceName=vmselect-vmks \
  --set opencost.opencost.prometheus.internal.port=8481 \
  --set opencost.opencost.prometheus.internal.path=/select/0/prometheus
```

#### Switching back to the bundled Prometheus

Uninstall both releases, then install this module again as shown in [Installation](#installation). Alert rules are kept.

- If you use finops-opencost, run its install command again with `--reset-values` instead of the flags above, plus any other settings you need. Otherwise Helm keeps the old address.
- If other clusters send metrics, install this module as the receiver. If you used the cluster version, also change the end of the exporters' `observabilityPlaneUrl` back to `/api/v1/write`.

```bash
helm uninstall observability-metrics-prometheus vmks --namespace openriti-observability-plane
```

## Storage and retention

In `singleCluster` and `multiClusterReceiver` modes, the Prometheus server stores its TimeSeries DataBase (TSDB) on a PersistentVolumeClaim by default, so metrics survive the pod being replaced by a restart, an eviction, a node drain or a chart upgrade. Alertmanager likewise persists its silences and notification log.

| Option                                                                                                            | Default   | Description                                                                             |
| ----------------------------------------------------------------------------------------------------------------- | --------- | --------------------------------------------------------------------------------------- |
| `kube-prometheus-stack.prometheus.prometheusSpec.storageSpec.volumeClaimTemplate.spec.resources.requests.storage` | `10Gi`    | Size of the Prometheus data volume.                                                     |
| `kube-prometheus-stack.prometheus.prometheusSpec.storageSpec.volumeClaimTemplate.spec.storageClassName`           | _(unset)_ | StorageClass for the Prometheus volume. Unset means the cluster's default StorageClass. |
| `kube-prometheus-stack.prometheus.prometheusSpec.retention`                                                       | `10d`     | Time-based retention.                                                                   |
| `kube-prometheus-stack.prometheus.prometheusSpec.retentionSize`                                                   | `8GiB`    | Size-based retention, ~80% of the volume. See [Sizing the volume](#sizing-the-volume).  |
| `kube-prometheus-stack.alertmanager.alertmanagerSpec.storage.volumeClaimTemplate.spec.resources.requests.storage` | `1Gi`     | Size of the Alertmanager data volume (silences and notification log).                   |

> **A default StorageClass is required.** With no default StorageClass and no explicit `storageClassName`, the PVCs stay `Pending` and the pods never start. Check with `kubectl get storageclass`.

### Using a specific StorageClass

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --namespace openriti-observability-plane --reset-then-reuse-values \
  --set kube-prometheus-stack.prometheus.prometheusSpec.storageSpec.volumeClaimTemplate.spec.storageClassName=<your-storage-class> \
  --set kube-prometheus-stack.alertmanager.alertmanagerSpec.storage.volumeClaimTemplate.spec.storageClassName=<your-storage-class>
```

### Sizing the volume

`retention` and `retentionSize` both apply, and whichever is reached first evicts the oldest data. `retentionSize` must stay below the volume size, because Prometheus only deletes completed blocks to honour it, while the write-ahead log, the in-memory head chunks and compaction scratch space also occupy the volume and cannot be reclaimed. Leaving `retentionSize` unbounded on a fixed-size volume lets the TSDB fill the disk, after which writes fail and Prometheus crash-loops.

**Change both together**, keeping `retentionSize` at roughly 80% of the requested storage:

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --namespace openriti-observability-plane --reset-then-reuse-values \
  --set kube-prometheus-stack.prometheus.prometheusSpec.storageSpec.volumeClaimTemplate.spec.resources.requests.storage=50Gi \
  --set kube-prometheus-stack.prometheus.prometheusSpec.retentionSize=40GiB
```

### Persisting the exporter agent WAL

In `multiClusterExporter` mode there is no TSDB — the PrometheusAgent only forwards samples — but it does buffer samples the receiver has not yet acknowledged in a WAL. That buffer is ephemeral by default, so samples are lost if the agent pod restarts while the receiver is unreachable. Enable a PVC for it on clusters where that matters:

| Option                                                        | Default         | Description                                                  |
| ------------------------------------------------------------- | --------------- | ------------------------------------------------------------ |
| `prometheusCustomizations.agent.persistence.enabled`          | `false`         | Persist the PrometheusAgent WAL on a PVC.                    |
| `prometheusCustomizations.agent.persistence.size`             | `2Gi`           | WAL volume size.                                             |
| `prometheusCustomizations.agent.persistence.storageClassName` | `""`            | StorageClass. Empty uses the cluster's default StorageClass. |
| `prometheusCustomizations.agent.persistence.accessMode`       | `ReadWriteOnce` | Access mode for the WAL volume.                              |

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --namespace openriti-observability-plane --reset-then-reuse-values \
  --set prometheusCustomizations.agent.persistence.enabled=true \
  --set prometheusCustomizations.agent.persistence.storageClassName=<your-storage-class>
```

### Running without persistence

To use ephemeral storage — metrics are then lost on every pod restart — hand the operator an `emptyDir`:

```bash
helm upgrade --install observability-metrics-prometheus \
  oci://cr.openriti.dev/openriti-platform/helm-charts/observability-metrics-prometheus \
  --namespace openriti-observability-plane --reset-then-reuse-values \
  --set-json 'kube-prometheus-stack.prometheus.prometheusSpec.storageSpec.emptyDir={}' \
  --set-json 'kube-prometheus-stack.alertmanager.alertmanagerSpec.storage.emptyDir={}'
```

### Removing the data volumes

`helm uninstall` does **not** delete the PVCs — they are owned by the StatefulSets rather than by Helm, and the retention policy is `Retain`. A later reinstall reuses them along with their existing metrics. Note also that a retained PVC keeps its original size, so a reinstall with a larger `storage` value will not grow it. To discard the data explicitly:

```bash
kubectl get pvc -n openriti-observability-plane \
  -l 'app.kubernetes.io/instance=openriti-observability,app.kubernetes.io/name in (prometheus,alertmanager)'

kubectl delete pvc -n openriti-observability-plane \
  -l 'app.kubernetes.io/instance=openriti-observability,app.kubernetes.io/name in (prometheus,alertmanager)'
```

## Verification

### Receiver cluster verification

Verify that the Prometheus receiver is running and accessible:

```bash
# Check Prometheus pod
kubectl get pods -n openriti-observability-plane -l app.kubernetes.io/name=prometheus

# Port-forward to access Prometheus UI
kubectl port-forward -n openriti-observability-plane svc/openriti-observability-prometheus 9091:9091

# Access http://localhost:9091 in your browser
```

### Exporter cluster verification

Verify that the PrometheusAgent is running and successfully writing metrics:

```bash
# Check PrometheusAgent pod
kubectl get pods -n openriti-observability-plane -l app.kubernetes.io/name=prometheus-agent

# Check PrometheusAgent logs for remote write activity
kubectl logs -n openriti-observability-plane -l app.kubernetes.io/name=prometheus-agent -f | grep -i remote_write

# Verify remote write metrics are increasing in central cluster
# Access central Prometheus UI and query: rate(prometheus_remote_storage_samples_total[5m])
```

## Troubleshooting

### Remote write connection issues

If remote write from exporter to receiver is failing:

1. Verify network connectivity between clusters
2. Check the remote write URL configuration is correct
3. Review PrometheusAgent logs for connection errors: `kubectl logs -n openriti-observability-plane -l app.kubernetes.io/name=prometheus-agent`
4. Verify the central Prometheus is accepting remote writes: check the receiver HTTPRoute and gateway configuration

### Metrics not appearing in central cluster

1. Check that exporter Prometheus is scraping metrics locally (port-forward and check `/api/v1/targets`)
2. Verify remote write configuration in exporter logs
3. Check that queue capacity and batch settings are appropriate for your metrics volume
4. Monitor central Prometheus for import errors: `rate(prometheus_tsdb_symbol_table_size_bytes[5m])`

### Prometheus pod stuck in Pending

The data volume could not be provisioned. Inspect the PVC and its events:

```bash
kubectl get pvc -n openriti-observability-plane
kubectl describe pvc -n openriti-observability-plane \
  prometheus-openriti-observability-db-prometheus-openriti-observability-0
```

- `no persistent volumes available for this claim and no storage class is set` — the cluster has no default StorageClass. Set one explicitly, see [Using a specific StorageClass](#using-a-specific-storageclass).
- `waiting for first consumer to be created before binding` — expected for StorageClasses with `volumeBindingMode: WaitForFirstConsumer`, including k3s/k3d `local-path`. The PVC binds once the pod is scheduled, so check the pod's own events instead.

### Prometheus crash-looping with "no space left on device"

The TSDB filled its volume. Either grow the volume or lower `retentionSize` / `retention` — see [Sizing the volume](#sizing-the-volume). Note that `local-path` volumes are backed by node disk and do not enforce the requested size, so on k3d the TSDB can grow past `10Gi` and fill the node's disk; `retentionSize` is the effective cap there.

## Dependencies

Bundled upstream Helm charts:

| Chart                 | Repository                                         |
| --------------------- | -------------------------------------------------- |
| kube-prometheus-stack | https://prometheus-community.github.io/helm-charts |

## Compatibility

> **Note:** The Helm chart versions specified in the installation commands above reflect the latest module version and is compatible with the development version of OpenRiti. Refer to the compatibility table below to determine the appropriate module version for your OpenRiti installation.

| OpenRiti Version | Module Version  |
| ------------------ | --------------- |
| v1.4.0 and later   | 0.11.x          |
| v1.1.x - v1.3.x    | 0.6.x - 0.8.x   |
| v1.0.x             | 0.3.x           |
