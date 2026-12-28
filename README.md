# couchbase-health-observer

Copyright 2026 Couchbase, Inc. Licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE).

A small Go service that watches a Couchbase cluster's health and, optionally, drives
automated multi-region failover on Kubernetes. Built by the Couchbase Delivery team for
a customer engagement.

It detects health with the **SDK per-service** signal: it `ping()`s each Couchbase
service and rolls the results up into a per-service and a global verdict. It runs in
one of two modes:

- **observe** (default) — serve `GET /health/couchbase` only. Something else (a load
  balancer, CloudWatch, an operator) reacts to the status.
- **active** — also run a control loop: when the cluster stays DOWN past a configurable
  `FailoverDelay`, repoint a connection-string ConfigMap to the secondary cluster and
  roll the dependent Deployments so their pods reconnect. Failover is automated;
  **failback is manual**.

```mermaid
flowchart TD
  P[gocb ping per service] --> C[Compute: per-service + global UP/DOWN]
  C --> H["/health/couchbase (503 when DOWN)"]
  C --> M{active mode?}
  M -- no --> H
  M -- yes --> S[state machine: sustained DOWN > FailoverDelay]
  S --> A[actuator: swap ConfigMap connstring + rollout-restart]
```

## Health model

- A service is **DOWN** if any of its endpoints is unreachable, **UP** only if all are
  reachable. After a Couchbase auto-failover the failed node leaves the cluster map, so
  `ping` reads UP again (the cluster has absorbed the loss).
- The **global** status is `DOWN` if any critical service is DOWN (or not observed),
  `DEGRADED` if every critical service is UP but a non-critical service is DOWN, else
  `UP`. `critical` is per-app config (e.g. `kv`, or `kv,query`). Non-critical services
  still appear in the JSON for observability.
- `DEGRADED` counts as healthy: it never starts the failover timer. The SDK cannot see
  failover state, so tolerance of transient blips lives in the consumer via
  `FailoverDelay`, not in the snapshot.
- `UNKNOWN` means the cluster answers but rejects the observer: a TLS or a login error.
  It never causes a switch. It resets the failover timer, and on the secondary it holds
  the switch.
- `GET /health/couchbase` returns the detailed JSON report: HTTP 200 when global is UP,
  DEGRADED or UNKNOWN, HTTP 503 when DOWN. `GET /healthz` is a static liveness probe.

Example body (`reachable` is a count of reachable endpoints, `unreachable` lists the
hosts with a failing endpoint, `null` when none):

```json
{
  "status": "UP",
  "critical": ["kv"],
  "services": {
    "kv":    {"status": "UP", "reachable": 1, "unreachable": null},
    "query": {"status": "UP", "reachable": 1, "unreachable": null}
  },
  "reason": "all critical services reachable",
  "checkedAt": "2026-06-22T12:00:00Z"
}
```

## Build and run

```bash
go build ./cmd/svchealthcheck                       # build
go run ./cmd/svchealthcheck --conn couchbase://localhost --critical kv   # observe mode
```

> Note: the SDK must be able to reach **every** node's internal address. Against a
> Docker Compose or Kubernetes cluster this means running the observer **inside** that
> network (see below), not from the host.

## Container image

Published multi-arch (`linux/amd64` + `linux/arm64`) to the GitHub Container Registry
(`ghcr.io`), under the repo's Packages. Tagging policy:

- push to **main** → `edge` + `sha-<sha>` (dev builds; **no `latest`**)
- push a **`vX.Y.Z` tag** → `vX.Y.Z`, `X.Y`, and `latest`

```
ghcr.io/couchbase-ps/couchbase-health-observer:edge        # latest main build
ghcr.io/couchbase-ps/couchbase-health-observer:vX.Y.Z      # a release
ghcr.io/couchbase-ps/couchbase-health-observer:latest      # newest release
```

GitHub Actions (`.github/workflows/docker-publish.yml`) builds/pushes per the policy
above using the automatic `GITHUB_TOKEN` (no external registry secrets; PRs run `ci.yml`
only). Tagging a `vX.Y.Z` release also generates the changelog and a GitHub release
(`.github/workflows/release.yml`, git-cliff + `cliff.toml`).

> The package is private until you set it public (repo → Packages → package settings →
> change visibility), which is needed for pulls from outside the org (e.g. the EKS demo).

## Helm chart

The observer also ships as a Helm chart, published on every `vX.Y.Z` tag. Chart version,
`appVersion` and image tag move together, so one number describes the whole artifact.

```
helm install observer oci://ghcr.io/couchbase-ps/charts/couchbase-health-observer \
  --version X.Y.Z --namespace observer --create-namespace --values my-values.yaml
```

The packaged `.tgz` is attached to the GitHub release for pipelines that cannot pull OCI
charts. Full values reference and the credential, TLS and RBAC behaviour:
[charts/couchbase-health-observer/README.md](charts/couchbase-health-observer/README.md).

`deploy/k8s/*.yaml` remain for non-Helm users, but they are **generated** from the chart
by `hack/render-manifests.sh` and CI fails when they drift. Edit the chart, never those
files.

Support status: the observer is a Couchbase **Delivery team** artifact, maintained on a
best-effort basis. It is not a product release and is not covered by product support.

## Observer health & observability

The observer serves three **separate** signals — never conflate them:

- `/health/couchbase` — database reachability (AWS ALB quorum path).
- `/healthz` — liveness: is the active loop alive? (kubelet livenessProbe)
- `/readyz` — readiness: is the observer wired to act (K8s API reachable)? (kubelet readinessProbe)
- `/metrics` — Prometheus self-observability.

Never point liveness/readiness at `/health/couchbase`. Details:
[docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) and
[docs/RUNBOOK-failover-failback.md](docs/RUNBOOK-failover-failback.md).

## Prebuilt binaries (run without Docker)

Each `vX.Y.Z` release attaches static, cross-OS `svchealthcheck` binaries (built by
`release.yml`) plus a `checksums.txt`:

- `linux` / `darwin` / `windows` × `amd64` / `arm64`
- archive name: `couchbase-health-observer_vX.Y.Z_<os>_<arch>.{tar.gz,zip}`

Download, extract, and run the binary directly (it's CGO-free, no dependencies):

```bash
./svchealthcheck --conn couchbase://<host> --critical kv   # observe mode
```

Build locally (multi-arch) with buildx:

```bash
docker buildx build --platform linux/amd64,linux/arm64 \
  -t ghcr.io/couchbase-ps/couchbase-health-observer:dev --push .
```

### Flags

| Flag | Default | Purpose |
|---|---|---|
| `--actuators` | (empty) | what to do on a switch: `k8s`, `webhook`, or `k8s,webhook`; empty = observe only |
| `--conn` | `couchbase://localhost` | connection string of the primary |
| `--bucket` | `travel-sample` | bucket used for the KV ping |
| `--user` / `--pass` | `Administrator` / `password` | Couchbase credentials (or env `CB_USER` / `CB_PASS`) |
| `--user-file` / `--pass-file` | (empty) | the same credentials read from files, one value per file |
| `--secondary-user` / `--secondary-pass` | (empty) | login on the secondary cluster (or env `CB_SECONDARY_USER` / `CB_SECONDARY_PASS`); empty = the primary credentials |
| `--secondary-user-file` / `--secondary-pass-file` | (empty) | the same secondary credentials read from files |
| `--critical` | `kv` | comma-separated services that drive the global verdict |
| `--tls-cert-path` | (empty) | PEM CA cert to trust for `couchbases://` TLS |
| `--tls-skip-verify` | `false` | skip TLS server-cert verification (insecure); wins over `--tls-cert-path` if both set |
| `--addr` | `:8080` | HTTP listen address |
| `--interval` | `5s` | active-mode poll interval |
| `--failover-delay` | `150s` | sustained DOWN before switching; set above the cluster auto-failover timeout |
| `--secondary-conn` | (empty) | connection string to switch to (every actuator needs it) |
| `--namespace` | `default` | default namespace for unqualified `--configmap`/`--deployments` entries (`k8s` actuator) |
| `--configmap` | `cb-conn` | comma list of connstring ConfigMaps, each `ns/name` or a bare name (`k8s` actuator) |
| `--config-key` | `connstring` | key inside that ConfigMap (`k8s` actuator) |
| `--deployments` | (empty) | comma list of Deployments to roll on switch, each `ns/name` or a bare name (`k8s` actuator) |
| `--dry-run` | `false` | log the switch but make no changes (every actuator) |
| `--webhook-url` | (empty) | switch webhook endpoint; required when `--actuators` includes `webhook` |
| `--webhook-user` | (empty) | webhook basic-auth user (or env `WEBHOOK_USER`) |
| `--webhook-pass` | (empty) | webhook basic-auth password (or env `WEBHOOK_PASS`) |
| `--webhook-header` | (empty) | extra request header `"Key: Value"`; repeatable (or env `WEBHOOK_HEADER`, one per line) |
| `--webhook-user-file` / `--webhook-pass-file` / `--webhook-header-file` | (empty) | the same webhook credentials read from files; the header file holds one header per line |
| `--webhook-timeout` | `3s` | per-attempt webhook timeout; keep `2*probe-timeout + (retries+1)*timeout + backoff` under `3*interval` |
| `--webhook-retries` | `2` | extra webhook attempts after the first |
| `--webhook-ca-cert` | (empty) | PEM CA cert to trust for the webhook TLS connection |
| `--webhook-skip-verify` | `false` | skip webhook TLS server-cert verification (insecure); wins over `--webhook-ca-cert` |

`--actuators` names the actions taken when a switch is due: `k8s` patches the
connstring ConfigMaps and rolls the Deployments, `webhook` POSTs the switch request
to `--webhook-url`, and `k8s,webhook` does both. The switch latch follows whatever
actuator can actually move the applications: with `k8s` enabled the latch follows
the Kubernetes result alone (a failed webhook POST is logged as an error but does
not block it), and with `webhook` as the only actuator the latch follows the
webhook result, so a dropped POST still retries next tick. Empty (the default)
observes only.

Keep credentials out of the command line: use the file flags, or the environment
variables. A flag wins over the environment variable. A file next to either one is a
startup error. The Helm chart always mounts files.

One observer can drive several namespaces in one switch. Qualified and unqualified
entries mix freely, so an existing single-namespace config keeps working:

```bash
go run ./cmd/svchealthcheck --actuators k8s \
  --namespace default \
  --configmap cb-conn,payments/cb-conn,orders/cb-conn \
  --deployments mock-app,payments/api,payments/worker,orders/web \
  --secondary-conn couchbase://region-b-srv.region-b.svc
```

Every ConfigMap is patched with the same `--config-key`. A target that fails (missing
ConfigMap, missing RBAC) does not block the others: the observer logs the failure,
skips only that namespace's Deployments, and retries on its next tick.

When a critical service is down, the JSON and the log also say why: `cause` is `dns`,
`refused`, `timeout`, `tls`, `auth`, `bucket` or `other`, with `causeHost` and
`causeDetail`. See `docs/DEPLOYMENT.md`.

`--log-level debug` includes the Couchbase SDK log. Set `GOCB_VERBOSE=1` for the raw
verbose SDK log on stderr instead.

With the `k8s` actuator the Kubernetes client uses `KUBECONFIG` if set (local / kind), otherwise
in-cluster config. The observer ServiceAccount needs `get`/`update` on `configmaps` and
`deployments` in every target namespace. The chart renders a `ClusterRole` plus one
`RoleBinding` per target namespace, derived from the `--configmap` and `--deployments`
targets; see `docs/DEPLOYMENT.md` for the cluster-wide alternative.

## Manual testing — Docker Compose (observe mode)

The compose harness brings up a 5-node Couchbase EE 8.0.1 cluster (3 data + 2
index/query) plus the observer in **observe** mode, all on one network. This validates
the detector and the auto-failover-absorption behaviour.

```bash
COMPOSE="docker compose -f deploy/compose/docker-compose.yml"

# 1. Bring up the cluster + observer (builds the image; ~90-150s to init + load travel-sample)
$COMPOSE up -d --build

# 2. Baseline: global UP, every service reachable
curl -s localhost:8080/health/couchbase | jq

# 3. Kill a data node -> kv has an unreachable endpoint -> global DOWN (HTTP 503)
docker stop cb-data-2
sleep 10
curl -s localhost:8080/health/couchbase | jq '.status'      # "DOWN"

# 4. Couchbase auto-failover (30s timeout) absorbs the node -> back to UP
#    (the node leaves the cluster map, so ping stops trying to reach it)
sleep 30
curl -s localhost:8080/health/couchbase | jq '.status'      # "UP"

# 5. Tear down (and release host port 8080)
$COMPOSE down -v
```

> If step 2 always returns DOWN: check `lsof -nP -iTCP:8080 -sTCP:LISTEN` for a stray
> host process (e.g. a leftover `go run ./cmd/svchealthcheck` bound to `localhost`)
> squatting on port 8080 and intercepting the curls.

### TLS (couchbases://)

For a cluster with a private-CA / self-signed cert, either trust its CA or skip
verification:

```bash
# trust the cluster CA (fetch it from any node's REST API)
curl -fsu Administrator:password http://<node>:8091/pools/default/certificate > ca.pem
go run ./cmd/svchealthcheck --conn couchbases://<node> --critical kv --tls-cert-path ca.pem

# or skip verification (dev / trusted network only)
go run ./cmd/svchealthcheck --conn couchbases://<node> --critical kv --tls-skip-verify
```

Automated e2e for both (plus a negative control proving verification is
enforced): `test/compose/tls_e2e.sh`.

## Manual testing — Kubernetes (kind, active mode)

This exercises the full active path: two single-Helm-release Couchbase clusters in
separate namespaces (`region-a` primary, `region-b` secondary), a mock app reading the
connstring from a ConfigMap, and the observer in active mode. Requires `docker`,
`kind`, `kubectl`, and `helm`.

```bash
ROOT=$(pwd)
KIND=couchbase-health-observer
CHART=deploy/kind/couchbase-cluster

# 1. Create the kind cluster and load the observer image
kind create cluster --name "$KIND" --config deploy/kind/cluster.yaml
docker build -t couchbase-health-observer:dev "$ROOT"
kind load docker-image couchbase-health-observer:dev --name "$KIND"

# 2. Build the pinned official Couchbase operator chart dependency
helm dependency build "$CHART"

# 3. Install each region (common values.yaml is the chart default, layered with the
#    region file). On a cold node the admission webhook may not be ready yet; just
#    re-run the command if it reports "failed calling webhook".
helm upgrade --install region-a "$CHART" -n region-a --create-namespace \
  --values "$CHART/region-a-values.yaml" --wait --timeout 20m
helm upgrade --install region-b "$CHART" -n region-b --create-namespace \
  --values "$CHART/region-b-values.yaml" --wait --timeout 20m

# 4. Wait for both clusters (region-a brings up 5 nodes + rebalance, can exceed 10m)
for r in region-a region-b; do
  kubectl wait --for=condition=Available --timeout=20m -n "$r" "couchbasecluster/$r"
done

# 5. Deploy the mock app and the active observer
kubectl apply -k deploy/kind/mock-app
helm upgrade --install observer charts/couchbase-health-observer \
  --values charts/couchbase-health-observer/values-examples/kind.yaml --wait --timeout 3m
kubectl rollout status deployment/observer --timeout=2m

# Baseline: the app's ConfigMap points at region-a
kubectl get configmap cb-conn -o jsonpath='{.data.connstring}'   # couchbase://region-a-srv.region-a.svc
```

### Scenario A — single-node loss is absorbed, observer does NOT switch

With 3 data nodes + replica 1 and a 5s auto-failover timeout, losing one node is
absorbed by Couchbase well inside the 30s `FailoverDelay`, so the observer must keep
pointing at region-a.

```bash
# Pause the operator so the deleted pod is not rescheduled (the surviving Couchbase
# nodes are what react), then kill one node.
kubectl patch couchbasecluster region-a -n region-a --type=merge -p '{"spec":{"paused":true}}'
kubectl delete pod region-a-0000 -n region-a --force --grace-period=0

# Watch for ~45s: connstring must stay region-a
for _ in $(seq 1 22); do
  kubectl get configmap cb-conn -o jsonpath='{.data.connstring}'; echo
  sleep 2
done
# Expected: still couchbase://region-a-srv.region-a.svc throughout
```

### Scenario B — full outage triggers the switch

```bash
# Take the rest of region-a down: KV is now unreachable and stays DOWN past FailoverDelay
kubectl delete pod -l couchbase_cluster=region-a -n region-a --force --grace-period=0

# The observer switches the ConfigMap to region-b and rolls the app
kubectl get configmap cb-conn -o jsonpath='{.data.connstring}'   # -> couchbase://region-b-srv.region-b.svc
kubectl rollout status deployment/mock-app --timeout=2m
kubectl logs -l app=mock-app --tail=5                            # logs the region-b connstring

# Useful while debugging
kubectl logs deployment/observer --tail=50

# Tear down
kind delete cluster --name "$KIND"
```

> Cold start: at boot the observer reads the target ConfigMaps. If they already hold
> the secondary connection string it adopts the switched state (`adopt_switched`): no
> second switch, no roll. If only some do (`adopt_mixed`), the switch stays pending. An
> observer that boots into an already-down primary with the ConfigMaps still on the
> primary switches after `FailoverDelay`, like a warm one.

## Tests

Tests are grouped by stack under `test/<stack>/`, and each stack is **fully independent** — you can run any one on its own without the others. Infra for each stack lives under the matching `deploy/<stack>/`.

| Stack | Command | Needs | What it does |
|---|---|---|---|
| unit | `go test ./...` | Go only | Unit tests (detector, state machine, actuator). No cluster. |
| compose | `./test/compose/e2e.sh` | Docker | Detector e2e: baseline UP → kill a node → DOWN → auto-failover → UP. Auto-cleans up. |
| kind (render) | `./test/kind/render.sh` | helm, kubectl | Render-only: builds the chart dependency, asserts both regions + manifests template correctly. Fast, no cluster created. |
| kind (switch) | `./test/kind/e2e_switch.sh` | docker, kind, kubectl, helm | Active-mode e2e: installs both regions, scenario A (no switch) + scenario B (switch + rollout). Creates and deletes its own kind cluster. `KEEP_KIND=1` keeps it. |
| kind (switch-lambda) | `./test/kind/switch_lambda_e2e.sh` | kind, kubectl, go | Runs the switch Lambda binary one-shot against kind: a synthetic ALARM flips `cb-conn` to the secondary and rolls the app; an OK event is a no-op. Creates and deletes its own cluster. |
| aws (localstack) | `PHASE=infra\|lambda\|all ./test/aws/localstack.sh` | localstack, awslocal (+ tflocal/go per phase) | Two phases (default `all`): `infra` asserts the aggregation Terraform shapes (TG, internal ALB→listener→TG, quorum alarm dims, SNS); `lambda` deploys the real switch-lambda binary and confirms SNS invokes it. Each phase self-cleans. **Tier:** `lambda` runs on the LocalStack **free tier** (lambda+sns only); `infra`/`all` need an **elbv2-capable tier**. |
| aws (real account) | `VPC_ID=… SUBNET_IDS=…,… ./test/aws/aws.sh` | terraform, aws CLI, authenticated AWS | Real-AWS fidelity: applies the module, registers an unreachable stand-in target (no compute), and confirms `UnHealthyHostCount` → quorum alarm `ALARM` → SNS delivered to a temp SQS queue. Tears everything down (`KEEP=1` to keep). |

Each stack is isolated: `compose` only touches Docker Compose, `kind` only its own kind cluster, `aws` only Terraform/LocalStack or your AWS account. None share state, so they can run in any order or alone.

## Repository layout

```text
pkg/svchealth/        SDK per-service health detector (types, prober, Compute, HTTP handler)
pkg/state/            anti-flap state machine (FailoverDelay, adopted switched state)
pkg/actuator/         Kubernetes actuator (ConfigMap swap + rollout-restart)
pkg/event/            parse the SNS-wrapped CloudWatch alarm (switch Lambda)
pkg/switchhandler/    actuate the switch only on ALARM, reusing pkg/actuator (switch Lambda)
cmd/svchealthcheck/   server + active control loop
cmd/switch-lambda/    SNS-triggered Lambda for the distributed-quorum path
deploy/compose/       5-node Couchbase EE 8.0.1 compose harness (compose detector stack)
charts/couchbase-health-observer/  the observer Helm chart (deploy/k8s is generated from it)
hack/render-manifests.sh          regenerate deploy/k8s from the chart
deploy/kind/          kind cluster, official Couchbase Helm chart wrapper, mock app fixtures (kind switch stack)
deploy/aws/           distributed-quorum AWS aggregation: monitoring target group + quorum alarm + SNS (Terraform)
deploy/aws/lambda/    switch Lambda Terraform (SNS subscription + IAM + optional VPC)
test/compose/         compose stack e2e
test/helm/            chart lint + render assertions (no cluster needed)
test/kind/            kind stack render + switch + switch-lambda e2e
test/aws/             aws stack localstack + real-account scripts
HANDOFF.md            running build/handoff log
AGENTS.md             operating rules for any agent working in this repo
```

## License

Copyright 2026 Couchbase, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this
project except in compliance with the License. You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under
the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
KIND, either express or implied. See the [LICENSE](LICENSE) file for the specific
language governing permissions and limitations under the License.
