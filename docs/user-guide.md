# Perses Operator Documentation

This documentation provides information on how to use the Perses Operator custom resources to manage Perses installations in Kubernetes.

## Table of Contents

- [Custom Resources](#custom-resources)
  - [Perses](#perses)
  - [PersesDatasource](#persesdatasource)
  - [PersesDashboard](#persesdashboard)
- [Examples](#examples)
- [Project Management](#project-management)
- [Tags](#tags)
- [Secrets](#secrets)
  - [Secret files](#secret-files)
- [Trusted Perses Instances](#trusted-perses-instances)
- [Cache and Watch Filtering](#cache-and-watch-filtering)
- [Troubleshooting](#troubleshooting)

## Custom Resources

The Perses Operator introduces the following Custom Resource Definitions (CRDs):

### Perses

The `Perses` CRD is the main resource that deploys and configures a Perses server instance.

The Perses server instances are namespace-scoped, the operator will deploy a Perses server in the same namespace as the Perses CR. Datasources and dashboards created in other namespaces will be synchronized across all Perses servers in the cluster.

#### Specification

```yaml
apiVersion: perses.dev/v1alpha2
kind: Perses
metadata:
  name: perses-sample
  namespace: perses-dev
spec:
  # Optional configuration for the Perses client that the operator will use to connect to Perses servers
  client:
    tls:
      enable: true
      caCert:
        type: secret
        name: perses-certs
        certPath: ca.crt
      userCert:
        type: secret
        name: perses-certs
        certPath: tls.crt
        privateKeyPath: tls.key

  # Optional container image to use as the Perses server operand
  image: docker.io/persesdev/perses:v0.53.1

  # Optional service configuration
  service:
    name: perses-service
    annotations:
      my.service/annotation: "true"

  # A Complete Perses configuration https://perses.dev/perses/docs/configuration/configuration/
  config:
    database:
      file:
        folder: "/perses"
        extension: "yaml"
    ephemeral_dashboard:
      enable: false
      cleanup_interval: "1s"

  # Optional TLS configuration
  tls:
    enable: true
    caCert:
      type: secret
      name: perses-certs
      certPath: ca.crt
    userCert:
      type: secret
      name: perses-certs
      certPath: tls.crt
      privateKeyPath: tls.key

  replicas: 1

  # Optional resource limits and requests
  resources:
    limits:
      memory: 500Mi
    requests:
      memory:

  containerPort: 8080

  # Optional log level for Perses server
  # Possible values: panic, fatal, error, warning, info, debug, trace
  logLevel: debug

  # Optional: include the calling method as a field in the log
  logMethodTrace: true

  livenessProbe:
    initialDelaySeconds: 30
    periodSeconds: 10
    timeoutSeconds: 5
    successThreshold: 1
    failureThreshold: 3

  readinessProbe:
    initialDelaySeconds: 30
    periodSeconds: 10
    timeoutSeconds: 5
    successThreshold: 1
    failureThreshold: 3

  # Optional additional volumes and volumeMounts
  volumes:
    - name: extra-config
      configMap:
        name: my-perses-config
  volumeMounts:
    - name: extra-config
      mountPath: /etc/perses/extra
      readOnly: true
```

### PersesDatasource

The `PersesDatasource` CRD allows you to define datasources that can be used in your Perses dashboards. These datasources provide the data for visualizations and panels.

The `PersesDatasource` configurations are namespace-scoped.
They will be created under a Perses project that corresponds to the namespace where the CR is created.
For instance, a `PersesDatasource` created in the `monitoring` namespace
will be created under the `monitoring` project in the Perses server.

To configure a secret to be used for proxy authentication,
you can create a Kubernetes Secret with the necessary credentials
and reference it in the `client` field used for the datasource proxy configuration.
This will create a Perses secret in the project corresponding to the namespace where the CR is created.
The secret will be named after the Datasource name with a `-secret` suffix.
The secret must be referenced in `spec.config.spec.proxy.spec.secret`.

#### PersesGlobalDatasource

The `PersesGlobalDatasource` CRD allows you to define global datasources that are accessible across all Perses projects.
The API is the same as `PersesDatasource`, but the resources are globally scoped.
No project mapping is created and a `GlobalSecret` is created for proxy authentication if needed.

#### Specification

```yaml
apiVersion: perses.dev/v1alpha1
kind: PersesDatasource
metadata:
  name: prometheus-through-proxy
  namespace: monitoring
spec:
  config: # A complete spec of a Perses datasource: https://perses.dev/perses/docs/api/datasource/
    kind: PrometheusSource
    spec:
      default: true
      proxy:
        kind: HTTPProxy
        spec:
          url: "https://prometheus-server.monitoring.svc.cluster.local:9090"
          secret: prometheus-through-proxy-secret

  # Optional datasource proxy client configuration
  client:
    tls:
      enable: true
      caCert:
        type: secret # May be of type `secret`, `configmap` or `file`
        name: prometheus-certs # In this case the k8s secret name
        certPath: ca.crt # The key
      userCert:
        type: secret # May be of type `secret`, `configmap` or `file`
        name: prometheus-certs
        certPath: tls.crt
        privateKeyPath: tls.key
```

```yaml
apiVersion: perses.dev/v1alpha1
kind: PersesDatasource
metadata:
  name: prometheus
  namespace: monitoring
spec:
  config: # A complete spec of a Perses datasource: https://perses.dev/perses/docs/api/datasource/
    kind: PrometheusSource
    spec:
      default: true
      directUrl: "https://prometheus.demo.prometheus.io"
```

### PersesDashboard

The `PersesDashboard` CRD allows you to define Perses dashboards directly using Kubernetes resources. This enables dashboard-as-code practices and GitOps workflows in conjunction with [percli](https://perses.dev/perses/docs/cli/) and the [Perses Go SDK](https://perses.dev/perses/docs/dac/go/).

The PersesDashboard configurations are namespace-scoped.

#### Specification

```yaml
apiVersion: perses.dev/v1alpha1
kind: PersesDashboard
metadata:
  name: kubernetes-overview
  namespace: monitoring
spec: # The complete spec of a Perses dashboard: https://perses.dev/perses/docs/api/dashboard/
  display:
    name: "Kubernetes Overview"
    description: "Overview of Kubernetes cluster metrics"
  variables:
    - kind: ListVariable
      spec:
        name: job
        allowMultiple: false
        allowAllValue: false
        plugin:
          kind: PrometheusLabelValuesVariable
          spec:
            labelName: job
  panels:
    defaultTimeSeriesChart:
      kind: Panel
      spec:
        display:
          name: Default Time Series Panel
        plugin:
          kind: TimeSeriesChart
          spec: {}
        queries:
          - kind: TimeSeriesQuery
            spec:
              plugin:
                kind: PrometheusTimeSeriesQuery
                spec:
                  query: up
  layouts:
    - kind: Grid
      spec:
        display:
          title: Row 1
          collapse:
            open: true
        items:
          - x: 0
            y: 0
            width: 2
            height: 3
            content:
              "$ref": "#/spec/panels/defaultTimeSeriesChart"
  duration: 1h
```

## Project Management

The Perses operator maps Perses projects to Kubernetes namespaces. When you create a namespace in Kubernetes, it can be used as a project in Perses. This approach simplifies resource management and aligns with Kubernetes native organization principles.

When reconciling Dashboards or Datasources the Perses operator synchronizes the namespace into a Perses project across all Perses servers in the cluster.

By default, the operator re-syncs `PersesDashboard`, `PersesDatasource`, and `PersesGlobalDatasource` resources to the Perses API every **5 minutes** (`--resource-sync-interval`) to repair external changes or deletions. Set the interval to `0` to disable periodic sync, except for datasources with managed credentials, which retain a five-minute interval.

## Tags

You can assign tags to Perses resources (dashboards, datasources, global datasources) using the `perses.dev/tags` annotation on the Kubernetes custom resource. Tags are specified as a comma-separated string:

```yaml
apiVersion: perses.dev/v1alpha2
kind: PersesDashboard
metadata:
  name: kubernetes-overview
  namespace: monitoring
  annotations:
    perses.dev/tags: "oncall,high_severity,production"
spec:
  config:
    display:
      name: "Kubernetes Overview"
    # ...
```

The operator parses the annotation, normalizes tags to lowercase, and populates the `tags` field on the corresponding Perses resource metadata when syncing to the Perses server. Tags can then be used for filtering and searching within the Perses UI. Duplicate tags (including duplicates resulting from case normalization) are automatically deduplicated.

The same annotation works on `PersesDatasource` and `PersesGlobalDatasource` resources.

Tag values must follow Perses tag validation rules: lowercase letters, numbers, spaces, hyphens, and underscores only, with a maximum of 50 characters per tag and 20 tags total.

## Encryption keys

Without an explicit key, the operator creates and reuses an immutable Secret named `<instance>-encryption-key` with a random **32-byte** `encryption-key` entry, even when authentication is disabled. Explicit key/key-file settings, including environment overrides, take precedence.

Back up the key **with its matching database**: deleting a Perses CR can delete its key Secret. Missing or replaced generated keys stop reconciliation rather than being regenerated. Instances sharing a database must use the same explicit key.

Key rotation invalidates login sessions and requires coordinated backend restarts. Use a maintenance window for multi-replica deployments; recovery is not atomic or guaranteed zero-downtime.

## Secrets

The operator manages Perses API secrets referenced by
[`PersesDatasource`](#persesdatasource) and
[`PersesGlobalDatasource`](#persesglobaldatasource) resources
under the `client` field for proxy configuration. Secrets created directly in Perses remain the administrator's responsibility.

Managed API secrets are resynced on every datasource reconciliation, even when configuration is unchanged. Repair after deletion or key changes waits for workload readiness and the next successful sync.

The api supports three types of secret sources:

- `secret`: Kubernetes Secret
- `configmap`: Kubernetes ConfigMap
- `file`: File mounted into a pod (see [Secret files](#secret-files) for which pod)

The api for these types are the same
but the keys ending in `Path` refer to a key within a secret or configmap
when using those types.

> [!NOTE]
> Most `file` references on datasources are read by the Perses server, so the file must be
> mounted into the Perses pod using `spec.volumes` and `spec.volumeMounts` on the `Perses` CR.
> The exception is `client.oauth.clientIDPath`, which is read by the operator. See
> [Secret files](#secret-files).

```yaml
apiVersion: perses.dev/v1alpha1
kind: PersesDatasource
metadata:
  name: prometheus-through-proxy
  namespace: monitoring
spec:
  config: ...
  # Optional datasource proxy client configuration
  client:
    basicAuth:
      type: secret
      name: k8s-basicauth-secret-name
      namespace: optional-namespacename # if the secret resides in another namespace
      username: "actual-username"
      passwordPath: "password-key-in-secret" # or an actual path if type is `file`
    oauth:
      type: secret
      name: k8s-oauth-secret-name
      # namespace: monitoring
      clientIDPath: client-id-key-in-secret
      clientSecretPath: client-secret-key-in-secret
      tokenURL: https://auth.example.com/token
      scopes:
        - read:metrics
      endpointParams:
        audience: prometheus
      authStyle: dunno
    tls:
      enable: true
      caCert:
        type: secret # May be of type `secret`, `configmap` or `file`
        name: prometheus-certs # In this case the k8s secret name
        certPath: ca.crt # The key in the secret
      userCert:
        type: secret # May be of type `secret`, `configmap` or `file`
        name: prometheus-certs
        certPath: tls.crt
        privateKeyPath: tls.key
```

> [!NOTE]
> The `basicAuth` and `oauth` fields are mutually exclusive.

### Secret files

When a secret source uses `type: file`, the file is read either by the Perses server or by the
operator, depending on the field:

| Resource                                      | Field                                                        | Read by       |
|-----------------------------------------------|--------------------------------------------------------------|---------------|
| `Perses`                                      | `spec.client.tls.caCert`                                     | operator      |
| `Perses`                                      | `spec.client.tls.userCert` (`certPath` and `privateKeyPath`) | operator      |
| `Perses`                                      | `spec.client.oauth` (`clientIDPath` and `clientSecretPath`)  | operator      |
| `PersesDatasource` / `PersesGlobalDatasource` | `client.oauth.clientIDPath`                                  | operator      |
| `PersesDatasource` / `PersesGlobalDatasource` | `client.oauth.clientSecretPath`                              | Perses server |
| `PersesDatasource` / `PersesGlobalDatasource` | `client.basicAuth.passwordPath`                              | Perses server |
| `PersesDatasource` / `PersesGlobalDatasource` | `client.tls.caCert` / `client.tls.userCert`                  | Perses server |

Files read by the **Perses server** must be mounted into the Perses pod using `spec.volumes` and
`spec.volumeMounts` on the `Perses` CR.

Files read by the **operator** must be mounted into the operator pod **and** be located inside a
directory listed in the operator's `--secret-file-allowed-directories` flag. The flag takes a
comma-separated list of absolute directory paths. It is empty by default, which means operator-side
file references are **disabled** and any resource using them fails reconciliation with:

```
file references in secrets are disabled; ask your administrator to configure --secret-file-allowed-directories
```

The operator enforces the following rules:

- Paths must be absolute and, after resolving symlinks, stay inside an allowed directory. Symlinks
  inside an allowed directory that point outside of it are rejected. Kubernetes Secret and
  projected volume mounts (which use `..data` symlinks) work as expected.
- The root directory `/` cannot be allowed.
- The following protected paths (and their parents, such as `/var` or `/etc`) cannot be allowed
  and are never read: `/var/run/secrets`, `/run/secrets`, `/proc`, `/sys`, `/etc/kubernetes`.
- Invalid flag values stop the operator at startup.
- For `spec.client.tls.userCert` with `type: file`, both `certPath` and `privateKeyPath` are required.

Example patch for the operator Deployment that mounts a Secret and allows the operator to read it:

```yaml
spec:
  template:
    spec:
      containers:
        - name: manager
          args:
            - --leader-elect
            - --secret-file-allowed-directories=/etc/perses-creds
          volumeMounts:
            - name: perses-creds
              mountPath: /etc/perses-creds
              readOnly: true
      volumes:
        - name: perses-creds
          secret:
            secretName: perses-operator-creds
```

> [!IMPORTANT]
> **Upgrading from earlier versions:** previous versions read operator-side `file` references
> from any path in the operator container. After upgrading, set
> `--secret-file-allowed-directories` to the directories where those files are mounted, or switch
> the affected fields to `type: secret` / `type: configmap`.

## Examples

### Simple Perses Installation

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: monitoring
---
apiVersion: perses.dev/v1alpha1
kind: Perses
metadata:
  name: perses
  namespace: monitoring
spec:
  image: docker.io/persesdev/perses:v0.53.1
  config:
    database:
      file:
        folder: "/perses"
        extension: "yaml"
    ephemeral_dashboard:
      enable: false
      cleanup_interval: "1s"
  containerPort: 8080
```

### Creating Datasources and Dashboards

```yaml
# Create a Prometheus datasource
apiVersion: perses.dev/v1alpha1
kind: PersesDatasource
metadata:
  name: prometheus-main
  namespace: monitoring
spec:
  config:
    display:
      name: "Default Datasource"
    default: true
    plugin:
      kind: "PrometheusDatasource"
      spec:
        directUrl: "https://prometheus.demo.prometheus.io"
---
# Create a dashboard
apiVersion: perses.dev/v1alpha1
kind: PersesDashboard
metadata:
  name: perses-dashboard-sample
  namespace: monitoring
spec:
  display:
    name: perses-dashboard-sample
  panels:
    defaultTimeSeriesChart:
      kind: Panel
      spec:
        display:
          name: defaultTimeSeriesChart
        plugin:
          kind: TimeSeriesChart
          spec: {}
        queries:
          - kind: TimeSeriesQuery
            spec:
              plugin:
                kind: PrometheusTimeSeriesQuery
                spec:
                  query: up
    seriesTest:
      kind: Panel
      spec:
        display:
          name: seriesTest
        plugin:
          kind: TimeSeriesChart
          spec: {}
        queries:
          - kind: TimeSeriesQuery
            spec:
              plugin:
                kind: PrometheusTimeSeriesQuery
                spec:
                  query: rate(caddy_http_response_duration_seconds_sum[$interval])
  layouts:
    - kind: Grid
      spec:
        display:
          title: Panel Group
          collapse:
            open: true
        items:
          - x: 0
            y: 0
            width: 12
            height: 6
            content:
              $ref: "#/spec/panels/defaultTimeSeriesChart"
          - x: 12
            y: 0
            width: 12
            height: 6
            content:
              $ref: "#/spec/panels/seriesTest"
  variables:
    - kind: ListVariable
      spec:
        name: interval
        allowAllValue: false
        allowMultiple: false
        plugin:
          kind: StaticListVariable
          spec:
            values:
              - value: 1m
                label: 1m
              - value: 5m
                label: 5m
        defaultValue: 1m
  duration: 1h
```

## Trusted Perses Instances

Anyone who can create a `Perses` resource controls the server the operator talks to, including its image.
To keep the operator's credentials and other tenants' data away from such servers, the operator only
trusts Perses instances in a configured set of namespaces. By default, this is the namespace the operator
runs in.

| Behavior                                                                            | Trusted instance | Untrusted instance                                                                  |
|-------------------------------------------------------------------------------------|------------------|-------------------------------------------------------------------------------------|
| `spec.client.kubernetesAuth.enable: true` sends the operator's ServiceAccount token | yes              | no, resources synced to it are marked degraded with reason `PersesConnectionFailed` |
| Receives `PersesDashboard` and `PersesDatasource` resources from its own namespace  | yes              | yes                                                                                 |
| Receives `PersesDashboard` and `PersesDatasource` resources from other namespaces   | yes              | no, they are skipped                                                                |
| Receives `PersesGlobalDatasource` resources                                         | yes              | no, they are skipped                                                                |

`instanceSelector` still applies on top of these rules. An untrusted instance is skipped silently so that
one tenant's instance cannot mark another tenant's resources as degraded.

### `--trusted-instance-namespaces`

Comma-separated list of trusted namespaces. Setting it replaces the default, so include the operator's
namespace if instances there should stay trusted.

```sh
# Trust the operator namespace and a platform namespace
--trusted-instance-namespaces=perses-operator-system,platform-monitoring

# Trust every namespace (previous behavior). Only use this when every user who can
# create a Perses resource is also trusted with the operator's ServiceAccount token.
--trusted-instance-namespaces=*
```

The operator reads its own namespace from the `POD_NAMESPACE` environment variable or, if unset, from the
mounted ServiceAccount. When it cannot determine it and the flag is not set, no namespace is trusted.

## Cache and Watch Filtering

The operator uses label-based cache filtering to reduce memory usage in clusters with many resources. Only resources relevant to the operator are cached and watched.

### Operator-managed resources

Resources created by the operator (Deployments, StatefulSets, ConfigMaps, Services) are automatically filtered by the label `app.kubernetes.io/managed-by=perses-operator`, which is applied to all operator-created resources. No configuration is needed.

### Secrets

By default, the operator only watches secrets labeled with `perses.dev/watch=true`. You must add this label to any Kubernetes Secret that should trigger reconciliation when changed (e.g., provisioning secrets, TLS certificates, authentication credentials):

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: my-perses-secret
  labels:
    perses.dev/watch: "true"
```

> [!NOTE]
> The label controls which secret changes trigger reconciliation. The operator can still read any secret by name via the Kubernetes API when referenced in a CR spec.

#### `--watch-secret-labels`

Override the default secret label selector with a custom expression using standard [Kubernetes label selector syntax](https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#label-selectors):

```sh
# Watch secrets with a custom label
--watch-secret-labels="my-operator.io/managed=true"

# Multiple requirements (AND logic)
--watch-secret-labels="team=platform,env=production"

# Set-based selectors
--watch-secret-labels="tier in (frontend,backend)"
```

#### `--watch-all-secrets`

Disable label filtering for secrets entirely, restoring the behavior of watching all secrets in the cluster. When set, `--watch-secret-labels` is ignored.

```sh
--watch-all-secrets=true
```

### Migrating from previous versions

Previous versions of the operator watched all secrets in the cluster. The operator now requires secrets to be labeled for watch-based change detection.

After upgrading, add the `perses.dev/watch: "true"` label to all secrets referenced by your Perses custom resources:

```sh
kubectl label secret <secret-name> perses.dev/watch=true
```

Until the label is added, changes to those secrets will not trigger reconciliation. Existing resources will continue to function because the operator reads secret data directly from the API when needed.

If you need time to label all secrets, you can temporarily restore the previous behavior:

```sh
--watch-all-secrets=true
```

## Troubleshooting

### Common Issues

1. **Connection issues with Perses server**:

   - Check if the Perses deployment is running correctly
   - Verify network policies allow access to the Perses service

2. **Operator not processing CRs**:

   - Check the operator logs for errors
   - Verify that the correct CRDs are installed

3. **Datasources not working**:

   - Verify the datasource URL is accessible from the Perses pods
   - Check that a proxy is correctly configured if needed
   - Check credentials if authentication is required
   - Look for errors in the Perses server logs

4. **Dashboards not appearing**:
   - Check that the dashboard is created in the correct namespace
   - Verify that referenced datasources exist and are accessible

For more detailed information or support, please visit the [Perses GitHub repository](https://github.com/perses/perses).
