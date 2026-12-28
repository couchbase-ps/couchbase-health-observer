# couchbase-health-observer — Agent Guide

Read first. Single source of truth for this repo, so you skip reading everything. Keep current when structure, conventions, or scope change.

## What this project is

**Observer** for Couchbase. Detects cluster health and (later phases) drives automated multi-region failover. Built by the Couchbase Delivery team for a customer engagement. **This repo is public: no customer name, environment name, host name or credential in any file, commit message or test fixture. Use placeholders (`app-dev`, `example.com`).**

Health detection has two signal paths (see durable wiki "Cluster Health Signal Detection"):
- **SDK per-service** (`pkg/svchealth`) — SDK `ping()` reachability per service, global = worst of app's *critical* services. **Path being implemented now.**
- **Cluster-API** (`pkg/clusterhealth`) — REST `/pools/default` + quorum-majority aggregation (UP/DEGRADED/DOWN). Sibling detector, **not yet implemented**.

Full Observer (later phases): health detector → anti-flap state machine (`FailoverDelay`) → REST `/health` API (`observe` mode) → Kubernetes actuator (ConfigMap connstring swap + `rollout restart`) → `active` mode. Failover automated, **failback manual**.

Actuator fans out: N connstring ConfigMaps + N Deployments, each ns-qualified (`ns/name`), best effort, retry until all converge. `--namespace` = default for unqualified entries.

Two actuators, picked by `--actuators` (`k8s`, `webhook`, `k8s,webhook`; empty = observe only: same loop, metrics + logs, no switch, no countdown): `k8s` = ConfigMap patch + Deployment roll; `webhook` = POST switch request (`pkg/notify`).

## Health model (SDK path)

- Service **DOWN if any endpoint unreachable**, **UP** only if all reachable. After auto-failover a node vanishes from cluster map, so ping reads UP (cluster absorbed it).
- **Global** = `DOWN` if any critical service DOWN (or unobserved), `DEGRADED` if criticals UP but non-critical DOWN, else `UP`. `critical` is per-app config (e.g. `["kv"]` or `["kv","query"]`). Non-critical services still appear in JSON for observability.
- `DEGRADED` = healthy for state machine (resets DOWN timer). SDK cannot see failover state: "don't react to transient blips" lives in **consumer** (`FailoverDelay`), not in snapshot.
- DOWN gets a **cause** (`cause.go`, `Evaluate`): TCP dial of failing critical nodes (dead node decides) + SDK typed error via `WaitUntilReady` + `stopOnConnectionError` retry strategy (per cluster; SDK logger is global, never parse it). `dns refused timeout tls auth bucket other`. Metric `observer_connection_error{cluster,cause}`.
- `tls`/`auth` cause = **`UNKNOWN`**, not DOWN: observer own problem, NEVER switch. Primary: countdown reset (UP is invisible while rejected, short outages would add up), no `observer_couchbase_up` series. Secondary: switch held. HTTP 200. Alert `ObserverRejectedByCluster`.
- Partial switch: `observer_active_region` + `observer_failover_total` move at FIRST patched ConfigMap, once per switch (`loop.moved`). `observer_target_converged{kind,target_namespace,target_name}` = per-target truth. Latch + probe target still wait for full convergence.
- One check <= 2x `probe-timeout`: pings parallel, then diagnosis.
- Endpoint `/health/couchbase` returns detailed JSON report (`reachable` = count, `unreachable` = hosts, `reason`, shape in `pkg/svchealth/types.go`); HTTP 503 when global DOWN, else 200.

## Layout

```text
pkg/svchealth/        SDK per-service health detector (types, prober, active-cluster prober, Compute, HTTP handler)
cmd/svchealthcheck/   server exposing /health/couchbase (`main.go` wiring, `loop.go` poll loop `tick`, runSwitch)
pkg/creds/            one credential from flag/env/file
pkg/notify/           switch webhook: Event payload, Notifier iface, HTTP notifier (auth/headers/retries/TLS)
deploy/compose/       5-node Couchbase EE 8.0.1 harness for the compose detector stack
charts/couchbase-health-observer/  observer Helm chart. Single source of truth for the k8s shape. OCI to ghcr.io/couchbase-ps/charts on vX.Y.Z + .tgz on the release. version = appVersion = image tag.
hack/render-manifests.sh          regenerates deploy/k8s from the chart. deploy/k8s is GENERATED, never hand-edit. ci.yml `chart` job fails on drift.
deploy/kind/          kind + official Couchbase Helm switch stack (mock-app in default, mock-app-b in app-b, webhook-receiver for scenario E). Observer itself installs from the chart with values-examples/kind.yaml.
deploy/aws/           distributed-quorum AWS aggregation infra (Terraform): monitoring TG + quorum alarm + SNS
test/<stack>/         per-stack tests, each independently runnable: test/compose, test/kind, test/aws, test/helm (chart lint+render, no cluster)
HANDOFF.md            running progress log — READ THIS to see what is done and what is next
```

## Conventions

- Go 1.22+, module `github.com/couchbaselabs/couchbase-health-observer`.
- **TDD**: failing test first, run red, implement, run green, commit. Small focused files, one responsibility each.
- Dependencies behind **interfaces** with mocks (e.g. `Prober`) so logic is unit-testable without a cluster.
- **Frequent commits**, one logical step each. **Rebase, never merge** (linear history).
- **Commit convention: gitmoji** (not Conventional Commits). Subject = `<emoji>(scope) #<issue>: <desc>` (scope and `#issue` optional), e.g. `✨(svchealth) #1: per-service rollup`, `🐛(eks-demo) #6: ...`, `📝 #5: ...`, `🎉 bootstrap`. Map: ✨ feature, 🐛 fix, 📝 docs, ✅ tests, ♻️ refactor, ⚡️ perf, 👷 CI, 🐳 docker/build, 🔧 tooling/config, 🎉 project init, 💥 breaking. `cliff.toml` groups these for the changelog (git-cliff); releases are cut by pushing a `vX.Y.Z` tag (see `.github/workflows/release.yml`).
- Integration tests build-tagged `//go:build integration`, need compose cluster up.
- Chart change = assertion first in `test/helm/render.sh`, then template, then `hack/render-manifests.sh`, then commit the regenerated `deploy/k8s`. Credentials never in args or env: Secret mounted as files + `--pass-file`; `credentialsDir` = files written by injector, no Secret; never `subPath` (never updates). RBAC = ClusterRole + RoleBinding per derived namespace, never ClusterRoleBinding. Repo is public: no customer name or value in the chart.
- **Docs stay compressed.** `AGENTS.md`, `CLAUDE.md`, `HANDOFF.md` maintained in caveman-speak (terse, articles/filler dropped, code/commands/paths/tables exact). After editing any of them, recompress: `/caveman:compress <file>` if the caveman skill is available, else compress inline by hand. No `.original.md` backups — git is the history.

## Workflow

- Work on a **feature branch**, never directly on `main`. Integrate by **rebase, never merge** (linear history).
- Authoritative spec is the plan + design in the Obsidian vault (paths below). Treat SDK per-service plan as spec for the health detector.
- **Per step:** failing test, run red, implement minimum, run green, then **update `HANDOFF.md`**, **commit** (one logical step), report what was done and how to verify before moving on.
- Don't implement many steps at once; keep each step independently testable and validated.
- If **superpowers** skills installed, drive work with them: `executing-plans` (or `subagent-driven-development`) to execute the plan task-by-task, `test-driven-development` per unit, `finishing-a-development-branch` when a phase completes.

## Build, test, run

```bash
go test ./...                                  # unit tests (no cluster needed)
# integration (needs the cluster):
docker compose -f deploy/compose/docker-compose.yml up -d   # ~90s to init + load travel-sample
go test -tags=integration ./...
go run ./cmd/svchealthcheck --conn couchbase://localhost --critical kv   # serve /health/couchbase
test/compose/tls_e2e.sh                        # TLS e2e: cert-path + skip-verify + negative control
```

`--log-level trace|debug|info|warn|error` (default `info`). Human-readable lines via a custom slog handler (`pkg/obslog` `NewHuman`): `HH:mm:ss.SSS LEVEL <component> <prose>` (components: observer/health/failover/actuator/cluster/probe/webhook). Events + levels + attrs unchanged, so a JSON handler is a later drop-in swap. INFO=state changes+switch actions; DEBUG=per-tick cluster detail; TRACE=per-endpoint ping. Events: `startup`, `active_config`, `adopt_switched`, `adopt_mixed`, `target_namespace_unpaired`, `liveness_window_tight`, `probe`, `health`, `cluster_detail`, `cluster_nodes`, `cluster_map[_change]`, `connection_error`, `connection_recovered`, `sdk`, `failover_countdown_start`, `switch_required/held/skipped`, `secondary_connect_failed`, `credentials_reloaded`, `credentials_reload_failed`, `probe_target`, `probe_target_held`, `probe_target_unavailable`, `configmap_patch`, `deployment_roll`, `roll_only`, `roll_skipped`, `switched`, `switch_noop`, `actuation_error`, `webhook_target`, `webhook_called`, `webhook_retry`, `webhook_failed`, `webhook_dropped`, `webhook_dry_run`, `webhook_body`, `webhook_insecure`, `webhook_window_tight`.

`--actuators=k8s,webhook`; empty = observe only.
Webhook flags: `--webhook-url --webhook-user --webhook-pass --webhook-header (repeatable) --webhook-timeout --webhook-retries --webhook-ca-cert --webhook-skip-verify`. Creds (`pkg/creds`): flag > env (`CB_USER`/`CB_PASS`/`WEBHOOK_USER`/`WEBHOOK_PASS`/`WEBHOOK_HEADER`) > default, or `--*-file`; file + flag/env = startup error; errors never show value. `--secondary-*` pair optional, default = SAME `credPair` as primary (one reload covers both); half a pair = startup error. `reloader` (`cmd/svchealthcheck/reload.go`) re-reads files each tick -> `SetAuthenticator` / notifier fields; bad file = keep last + WARN/60s.
Payload (`pkg/notify` `Event`): `configmaps`/`deployments` = ns-qualified `ns/name`, k8s-actuator only, omitted otherwise. No `namespace` field.
Switch latch follows whatever actuator can actually move the apps: k8s enabled -> latch = k8s result alone, webhook is then a notification only (its failure still errors + `observer_webhook_total{result=error}`, never blocks); webhook-only -> latch = webhook result (it IS the actuator) (#31, `runSwitch` in `cmd/svchealthcheck/switch.go`).

CI: `ci.yml` fast gate (fmt/vet/build/unit + terraform) runs on PRs + is
`workflow_call`ed by publish/release. `e2e.yml` runs GitHub-safe e2e in parallel
on PRs (all green, blocking, on ubuntu-latest): compose e2e, compose TLS e2e,
kind switch-lambda, kind region-switch. AWS e2e (`test/aws/*`) NOT in CI (needs
real AWS / LocalStack).

## Source design docs (Obsidian vault)

- Plan being executed: delivery vault, Observer folder, `20260619 SDK per-service health detection plan.md`
- Observer overall design: `.../20260617 Observer implementation design.md`
- Health-signal findings (durable): `Couchbase/wiki/Architecture Review/Cluster Health Signal Detection.md`

## Continuing the work

Read **HANDOFF.md** for current state and exact next step. Update it as you finish each step.
