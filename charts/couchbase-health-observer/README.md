# couchbase-health-observer

Helm chart for the Couchbase health observer: it probes a Couchbase cluster, serves the
verdict over HTTP and Prometheus, and can repoint applications at a secondary cluster on
a sustained outage.

> **Support status.** Delivered and maintained on a best-effort basis by the Couchbase
> Delivery team. This is not a Couchbase product release. It does not go through the
> product release train, it is not on the product documentation site, and it is not
> covered by product support or a product SLA.

## Requirements

- Kubernetes 1.23 or later
- Helm 3.8 or later (needed for the OCI registry path)
- The Prometheus Operator CRDs, only if you enable `monitoring.*`

## Install

From the OCI registry:

```bash
helm install observer oci://ghcr.io/couchbase-ps/charts/couchbase-health-observer \
  --version 0.6.0 \
  --namespace observer --create-namespace \
  --values my-values.yaml
```

From a packaged archive, for a pipeline that cannot pull OCI charts. Download
`couchbase-health-observer-<version>.tgz` from the GitHub release, then:

```bash
helm install observer ./couchbase-health-observer-0.6.0.tgz \
  --namespace observer --create-namespace \
  --values my-values.yaml
```

Keep your own values file in your own pipeline. The examples in `values-examples/` are
generic starting points: `actuator.yaml` (full switch), `webhook.yaml` (your own pipeline), `observe-only.yaml` (passive
sensor), `kind.yaml` (the end-to-end test stack).

## What it renders

| Object | Condition |
|---|---|
| Deployment, Service | always |
| ServiceAccount | `serviceAccount.create` |
| Secret | credentials given inline, and no `existingSecret` |
| ClusterRole, one RoleBinding per target namespace | `k8s` in `actuators` and `rbac.create` |
| CA Secret | `tls.caCert` or `webhook.caCert` given inline |
| PrometheusRule | `monitoring.prometheusRule.enabled` |
| ServiceMonitor | `monitoring.serviceMonitor.enabled` |

## Actuators

`actuators` names what the observer does when a switch is due.

| Value | Effect |
|---|---|
| `""` | observe only: check the cluster every `interval`, report it in `/health/couchbase`, the metrics and the logs, actuate nothing, need no RBAC |
| `k8s` | patch every target ConfigMap and roll every target Deployment |
| `webhook` | POST the switch request to `webhook.url`, touch nothing in Kubernetes |
| `k8s,webhook` | both. The latch follows the `k8s` result; a webhook failure logs an error and never blocks the switch |

Failover is automatic, failback is always manual.

## Credentials

Credentials never reach the container arguments or the environment. The chart mounts them
as files, one value per file, and passes the paths (`--user-file`, `--pass-file`).

- Inline `couchbase.username` and `couchbase.password` put the values in a chart-managed
  Secret, which means they also live in the Helm release history. Fine for evaluation.
- `couchbase.existingSecret` points at a Secret you create yourself, and wins over the
  inline values. Use it in production, and set `usernameKey` and `passwordKey` to match.

The webhook credentials behave the same way through `webhook.existingSecret`. For a
token-only webhook, set `webhook.headersKey` and set `usernameKey` and `passwordKey` to `""`.

The observer uses the same credentials on both clusters. For a different login on the
secondary, set `couchbase.secondaryExistingSecret` (or `secondaryUsername` and
`secondaryPassword`, or `secondaryCredentialsDir`) with the same key names. They cover the login of the observer only. The applications read their own credentials,
and a switch does not change those: they must work on both clusters.

A rotated Secret or file reaches the running observer without a restart, on the next loop
cycle after Kubernetes or the injector updates the file.

### Least-privilege user

Give the observer its own Couchbase user with one role: `data_reader` on the bucket in
`couchbase.bucket`. This is enough for `kv`, `query`, `search` and `analytics` (tested on
Couchbase Server 8.0.3).

```bash
couchbase-cli user-manage -c <node> -u <admin> -p <password> --set --auth-domain local \
  --rbac-username observer --rbac-password <password> --roles 'data_reader[observer]'
```

A user without a role on the bucket gives the cause `bucket` and the status `DOWN`, which
can cause a switch. Check `/health/couchbase` before you enable an actuator.

### With HashiCorp Vault

**Vault Secrets Operator.** The operator writes a Kubernetes Secret. Point
`couchbase.existingSecret` at it. Nothing else changes.

**Vault Agent Injector.** The agent writes files into the pod and no Secret exists. Point
`couchbase.credentialsDir` at them. The file names must match `usernameKey` and
`passwordKey`:

```yaml
podAnnotations:
  vault.hashicorp.com/agent-inject: "true"
  vault.hashicorp.com/role: observer
  vault.hashicorp.com/agent-inject-secret-username: secret/data/observer
  vault.hashicorp.com/agent-inject-template-username: |
    {{- with secret "secret/data/observer" -}}{{ .Data.data.username }}{{- end -}}
  vault.hashicorp.com/agent-inject-secret-password: secret/data/observer
  vault.hashicorp.com/agent-inject-template-password: |
    {{- with secret "secret/data/observer" -}}{{ .Data.data.password }}{{- end -}}
  vault.hashicorp.com/template-static-secret-render-interval: 30s
couchbase:
  credentialsDir: /vault/secrets
```

The last annotation sets how often the agent reads a static secret again. The Vault default
is 5 minutes. After a rotation, a new connection cannot log in during that time: the status
is then `UNKNOWN`. Tested with the Vault Helm chart and the Agent Injector.

**Vault CSI provider.** Mount the volume with `extraVolumes` and `extraVolumeMounts`, and
point `couchbase.credentialsDir` at the mount path.

## TLS

For a `couchbases://` connection, give the CA either inline as `tls.caCert` or as
`tls.existingCaSecret`. The chart mounts it read-only at `/etc/observer/tls` and sets
`--tls-cert-path` for you. `tls.skipVerify` exists for a lab and logs a warning at
startup. The webhook CA works the same way at `/etc/observer/webhook-ca`.

## Critical services

`couchbase.criticalServices` lists the services your applications cannot work without. The
default is `kv`. The names are `kv`, `query`, `search` and `analytics`.

| Service state | In the list | Not in the list |
|---|---|---|
| one endpoint unreachable | `DOWN`, the failover countdown starts | `DEGRADED`, no switch |
| service not on the cluster | `DOWN` | ignored |

Add a service only when its loss alone justifies a switch, and only when both clusters
run it. A secondary without a critical service is `DOWN`, so the switch stays on hold.

## Webhook

`values-examples/webhook.yaml` sends the switch request to your own endpoint, with the
token in a Secret. The body is JSON:

```json
{
  "event": "switch_required",
  "sent_at": "2026-12-28T12:00:00Z",
  "attempt": 1,
  "reason": "critical service \"kv\" has 3/3 endpoint(s) unreachable",
  "sustained_down_s": 150,
  "from": {"role": "primary", "conn": "couchbase://region-a-srv.region-a.svc", "label": "region-a", "nodes": ["10.0.1.5", "10.0.1.6", "10.0.1.7"]},
  "to": {"role": "secondary", "conn": "couchbase://region-b-srv.region-b.svc", "label": "region-b", "status": "UP"},
  "actuators": ["webhook"],
  "dry_run": false
}
```

`configmaps` and `deployments` are added when the `k8s` actuator is also on. The request
states the target, `to.conn`. The receiver must do nothing when the applications already
use it, because a retry or a restart sends the request again. Any 2xx answer counts as
delivered.

**GitLab pipeline trigger.** Use the URL form with the ref in the path:

```text
https://gitlab.example.com/api/v4/projects/<project id>/ref/main/trigger/pipeline?token=<trigger token>
```

The job reads the body from the file in `TRIGGER_REQUEST_BODY` (GitLab.com 19.7,
self-managed 19.8) or, with the full request around it, in `TRIGGER_PAYLOAD`. The GitLab
documentation shows this token only in the URL or a form field, not in a header. The URL is
a container argument, so the token is visible in the pod spec and in the Helm release. The
observer removes it from its logs. If that is not acceptable, put an endpoint that takes a
header in front of GitLab. See the
[GitLab documentation](https://docs.gitlab.com/ci/triggers/).

## RBAC

One ClusterRole holds the verbs, `get` and `update` on `configmaps` and
`apps/deployments`. One RoleBinding per target namespace grants them there only, so an
unlisted namespace stays unreachable even when a target names it. The chart never
renders a ClusterRoleBinding.

The namespace set is derived from the targets: an entry `app-b/cb-conn` yields `app-b`,
an unqualified entry yields `targets.namespace`. Set `rbac.namespaces` to override the
derivation.

## Values

| Key | Default | Meaning |
|---|---|---|
| `replicaCount` | `1` | Single active detector. More replicas duplicate the probing and the actuation. |
| `image.repository` | `ghcr.io/couchbase-ps/couchbase-health-observer` | Image. |
| `image.tag` | `""` | Empty means the chart `appVersion`. Never `latest`. |
| `image.pullPolicy` | `Always` | |
| `fullnameOverride` | `""` | Set to keep an existing install's object names. |
| `actuators` | `k8s` | See above. |
| `couchbase.connString` | `couchbase://localhost` | Primary cluster. |
| `couchbase.secondaryConnString` | `""` | Empty means no switch is possible. |
| `couchbase.bucket` | `travel-sample` | Bucket used for the probe. |
| `couchbase.criticalServices` | `kv` | Comma-separated. Losing one makes the cluster DOWN. |
| `couchbase.username`, `couchbase.password` | `Administrator`, `password` | Inline credentials. |
| `couchbase.existingSecret` | `""` | Wins over the inline credentials. |
| `couchbase.usernameKey`, `couchbase.passwordKey` | `username`, `password` | Secret keys, and the file names. |
| `couchbase.credentialsDir` | `""` | Directory where something else writes the files. No Secret is created or mounted. |
| `couchbase.secondaryUsername`, `couchbase.secondaryPassword`, `couchbase.secondaryExistingSecret`, `couchbase.secondaryCredentialsDir` | `""` | Login of the observer on the secondary cluster. Empty means the primary credentials. |
| `detector.interval` | `5s` | Probe period. |
| `detector.probeTimeout` | `2s` | Per-probe timeout. |
| `detector.failoverDelay` | `150s` | Sustained DOWN before a switch. Anti-flap. |
| `detector.logLevel` | `info` | `trace`, `debug`, `info`, `warn`, `error`. |
| `detector.dryRun` | `false` | Decide and log, change nothing. |
| `targets.namespace` | `default` | Namespace for unqualified entries. |
| `targets.configmaps` | `cb-conn` | Comma-separated `name` or `namespace/name`. |
| `targets.configKey` | `connstring` | Key inside each ConfigMap. |
| `targets.deployments` | `""` | Deployments to roll after the patch. |
| `rbac.create` | `true` | |
| `rbac.namespaces` | `[]` | Empty derives the set from the targets. |
| `tls.caCert`, `tls.existingCaSecret`, `tls.caSecretKey` | `""`, `""`, `ca.pem` | Couchbase CA. |
| `tls.skipVerify` | `false` | Insecure. |
| `webhook.url` | `""` | Required when the webhook actuator is on. |
| `webhook.username`, `webhook.password`, `webhook.existingSecret` | `""` | Webhook credentials. |
| `webhook.headers` | `[]` | Each entry is `Key: Value`. |
| `webhook.headersKey` | `""` | Read the header set from a Secret key instead. Not together with `webhook.headers`. |
| `webhook.credentialsDir` | `""` | Same as `couchbase.credentialsDir`, for the webhook files. |
| `webhook.timeout`, `webhook.retries` | `3s`, `2` | |
| `webhook.caCert`, `webhook.existingCaSecret`, `webhook.skipVerify` | `""`, `""`, `false` | Webhook TLS. |
| `service.type`, `service.port` | `ClusterIP`, `8080` | |
| `monitoring.serviceMonitor.enabled` | `false` | Needs the ServiceMonitor CRD. |
| `monitoring.prometheusRule.enabled` | `false` | Needs the PrometheusRule CRD. |
| `monitoring.prometheusRule.job` | `observer` | The scrape job label the alerts select on. |
| `extraArgs` | `[]` | Appended after the generated arguments. |
| `extraVolumes`, `extraVolumeMounts` | `[]` | Extra pod volumes and container mounts. |
| `resources`, `nodeSelector`, `tolerations`, `affinity`, `podAnnotations`, `podLabels` | | Standard. |

## Labels

Objects carry the standard Helm labels, so select the pods with
`app.kubernetes.io/name=couchbase-health-observer` (add
`app.kubernetes.io/instance=<release>` when several releases share a namespace). The
hand-written manifest used `app: observer` before this chart existed: update any
dashboard, scrape config or script that still selects on it.

## Probes

Liveness is `/healthz` (the loop is alive) and readiness is `/readyz` (the Kubernetes API
is reachable). Never repoint either at `/health/couchbase`: a Couchbase outage would then
restart the observer exactly when it must act.

## Without Helm

`deploy/k8s/observer.yaml` is generated from this chart and applies with `kubectl`. It is
a generated file: change the chart and run `hack/render-manifests.sh`, never edit it
directly.
