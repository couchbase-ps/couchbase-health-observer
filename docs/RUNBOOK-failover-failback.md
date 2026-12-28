# Runbook: Observer failover & failback

## What happens on a sustained primary outage (automatic)
1. The observer pings the primary each `--interval`; a critical service (e.g. `kv`)
   becomes unreachable -> global status `DOWN`.
2. The state machine requires `DOWN` sustained past `--failover-delay` (transient or
   auto-failover-absorbed losses do NOT switch). A restarted observer reads the
   target ConfigMaps at boot: if they already hold the secondary, it adopts that state
   (log `adopt_switched`) and does not switch or roll again.
3. Secondary guard: before switching, the observer probes the secondary. If it is not
   ready, the switch is held (metric `observer_secondary_up=0`, log
   `switch held: secondary not ready`) and retried next tick.
4. On switch: the observer patches `cb-conn.connstring` to the secondary and
   `rollout restart`s the configured Deployments. Apps reconnect on restart.
   `observer_failover_total` increments; `observer_active_region` flips. Both change
   when the first ConfigMap moves.
5. If a target cannot move (RBAC, missing object), the others still do and the observer
   retries each tick while the primary is `DOWN`. `observer_target_converged` is `0` for
   the target that is behind, and `ObserverTargetBehind` fires after 2 min. If the primary
   recovers first, the retries stop: fix the target and finish the switch by hand, or fail
   back.

## What to do for each cause
`/health/couchbase` gives `cause`, `causeHost` and `causeDetail`. The log line starts with
`Cannot use primary` or `Cannot use secondary`.

| Cause | Status | Action |
|---|---|---|
| `dns` | `DOWN` | Check the name in the connection string and the cluster DNS. |
| `refused` | `DOWN` | The host answers, the port is closed. Check the Couchbase process on `causeHost`. |
| `timeout` | `DOWN` | Check the node, the network path and the firewall rules. |
| `tls` | `UNKNOWN` | Check the CA (`tls.caCert`), the certificate expiry and the host names in the certificate. Restart the observer after a CA change. |
| `auth` | `UNKNOWN` | Compare the login in Couchbase and in the Secret or file. A corrected file applies without a restart. |
| `bucket` | `DOWN` | Check that the bucket exists and that the user has `data_reader` on it. |
| `other` | `DOWN` | Read `causeDetail`, then set the log level to `debug` for the SDK messages. |

**`UNKNOWN` on the primary**: the cluster is alive and rejects the observer, so the
observer cannot see an outage and does not switch. Fix it as soon as possible. Until then,
decide on a switch by hand.

**`UNKNOWN` or `DOWN` on the secondary** (`ObserverSecondaryNotReady`): no switch is
possible. Fix it before the primary has a problem.

**`ObserverTargetBehind`**: some applications use the secondary and some still use the
primary.
1. Read `kind`, `target_namespace` and `target_name` in the alert, and the `Actuation failed`
   log line. The usual reasons are a missing RoleBinding and a wrong name.
2. Fix it. While the primary is `DOWN`, the observer finishes the switch on the next check.
3. If the primary is healthy again, the observer does not retry. Move the target by hand, or
   fail back the targets that moved. Then restart the observer.

## Manual failback (operator-driven — never automatic)
After the primary recovers to healthy:

    # 1. Confirm the primary is healthy again (all data nodes Ready).
    kubectl -n region-a get pods -l couchbase_cluster=region-a

    # 2. Point cb-conn back to the primary.
    kubectl patch configmap cb-conn -p '{"data":{"connstring":"couchbase://region-a-srv.region-a.svc"}}'

    # 3. Roll the apps so they reconnect to the primary.
    kubectl rollout restart deployment/mock-app

    # 4. Always restart the observer: it still counts the switch as done, so it watches
    #    the secondary and does not switch again until it starts fresh.
    kubectl rollout restart deployment/observer

Failback is manual by design: the operator decides when the primary is trustworthy.

## Quorum-loss recovery (AWS eks-demo, ephemeral nodes)
If a test kills a majority of primary data nodes, Couchbase refuses failover and the
operator waits for manual action. Recreate the region (no PVCs = no data loss):
`helm uninstall` + reinstall the region chart, then reconnect the observer and flip
`cb-conn` back. (See the demo runbook "Failback gotcha" callout.)
