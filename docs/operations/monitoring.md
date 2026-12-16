# Monitoring

## Console site observations

Set `KFM_CONSOLE_READINESS` to a JSON object keyed by profile
`namespace/name`, then by `Primary` or `Failover`. Each check supplies a
Kubernetes Service `namespace` and `service` to observe. Set
`imported: true` to select MCS EndpointSlices from that site's cluster
ID. The console service account needs `list` on EndpointSlices in the
configured namespaces.

The console checks endpoints in the background and waits 15 seconds between
rounds. Each check has its own three-second deadline. The console labels the
last successful observation stale after a failed refresh or 45 seconds without
a new result. The displayed time is the last successful check. Until a check
succeeds, readiness is Unknown.

Set `cold: true` for intentionally scaled-down sites. They show
Standby when their slices are present, they have no ready endpoints,
and the site is neither active nor the current requested target. The
profile's transition actions remain responsible for service-specific
failover checks.

## Console action logs

An operation's action details show the current Job pods, including
container startup, image pull, running, and exit states. The console reads
up to 200 lines and 64 KiB of timestamped output per request. Operators can
follow the latest output while the operation remains active. The console
service account needs `get` on Jobs, `get` and `list` on Pods, and `get` on
`pods/log` in the configured profile namespaces. The API checks the
operation, Job owner, Pod owner, and container before returning logs.
Set `KFM_PEER_JOB_KUBECONFIG` to a mounted read-only kubeconfig path
when the console also needs to inspect Jobs on the other site.
Grant the same read permissions there only in the intended namespaces.

For history, ship action logs to a Loki server with the desired retention.
The [Alloy example](https://github.com/zyno-io/kube-failover-manager/blob/main/examples/action-logs/config.alloy) selects Pods
marked `kfm.zyno.io/action-job=true` and copies Kubernetes' Job name label
to `kfm_action_job`. Run a collector in each cluster that hosts action Jobs with
`get`, `list`, and `watch` on Pods and `get` on `pods/log` in the
configured namespaces. Set `KFM_ACTION_NAMESPACES` to the comma-separated
namespace list and `CLUSTER_ID` to the site's ID used by the console. Set
`KFM_LOKI_PUSH_URL` and supply the TLS trust bundle and optional client
identity through the example's file environment variables.

After verifying ingestion, set `KFM_GRAFANA_URL` to the HTTPS Grafana
base URL and `KFM_GRAFANA_LOKI_UID` to the Loki data source UID in the
console. Each Job's history links to its exact cluster, namespace, Job,
and action time window in Grafana Explore. Grafana enforces its own access
and retention. Only logs ingested by Loki can appear after Kubernetes
cleans up the Job pods.

SQL handoff and verification Jobs emit JSON events on stderr with the
runbook, phase, step, and elapsed milliseconds. Polling steps report an
attempt count and a categorized last error while the condition is pending.
Per-site probe results distinguish a connection timeout from a completed
probe with an unexpected result. Use these events to identify the time
spent inside the Job. Compare their timestamps with the action timestamps
in KFM to see time spent starting the Job or reconciling its result.

In Grafana Explore, start from the Job link and append `| json` to extract
the fields. For example, append `| json | event="pending"` to display
steps waiting on a condition. Structured diagnostics omit query text,
credentials, and upstream response bodies. Probe stdout remains available
to callers as a machine-readable result.

## Key Metrics to Watch

### Failover State

The `failover_active` gauge tells you which mode each FailoverService is in:

```txt
failover_active{namespace="default"}
```

Alert if failover has been active for an extended period (may indicate a forgotten failback):

```yaml
- alert: FailoverActiveExtended
  expr: failover_active == 1
  for: 1h
  labels:
    severity: warning
  annotations:
    summary: "Failover has been active for over 1 hour"
    description: "{{ $labels.name }} in {{ $labels.namespace }} has been in failover mode for more than 1 hour."
```

### Transition Failures

Monitor for reconcile errors that may indicate stuck transitions:

```yaml
- alert: FailoverReconcileErrors
  expr: increase(failover_reconcile_errors_total[5m]) > 0
  labels:
    severity: warning
  annotations:
    summary: "Failover reconcile errors detected"
    description: "{{ $labels.name }} in {{ $labels.namespace }} has reconcile errors in phase {{ $labels.phase }}."
```

### Action Failures

Track failed actions that may halt transitions:

```yaml
- alert: FailoverActionFailed
  expr: increase(failover_action_executions_total{result="failure"}[5m]) > 0
  labels:
    severity: critical
  annotations:
    summary: "Failover action failed"
    description: "Action {{ $labels.action }} ({{ $labels.type }}) failed for {{ $labels.name }} in {{ $labels.namespace }}."
```

### Transition Duration

Alert on slow transitions:

```yaml
- alert: FailoverTransitionSlow
  expr: histogram_quantile(0.99, rate(failover_transition_duration_seconds_bucket[1h])) > 300
  labels:
    severity: warning
  annotations:
    summary: "Failover transitions are taking too long"
```

### Remote Sync Health

Monitor sync duration for degradation:

```yaml
- alert: RemoteSyncSlow
  expr: histogram_quantile(0.99, rate(failover_remote_sync_duration_seconds_bucket[5m])) > 10
  labels:
    severity: warning
  annotations:
    summary: "Remote cluster sync is slow"
```

## Grafana Dashboard

### Suggested Panels

**Overview Row:**
- Failover state gauge per FailoverService (`failover_active`)
- Total transitions over time (`increase(failover_transitions_total[1h])`)
- Active transition phase (from `kubectl` or custom metric)

**Transitions Row:**
- Transition duration heatmap (`failover_transition_duration_seconds_bucket`)
- Transitions by direction (failover vs failback)
- Transition error rate

**Actions Row:**
- Action duration by type (`failover_action_execution_duration_seconds_bucket`)
- Action success/failure rate (`failover_action_executions_total` by result)
- Failed action table

**Infrastructure Row:**
- Connection kill phases (`failover_connection_kill_phases_total`)
- Remote sync duration (`failover_remote_sync_duration_seconds_bucket`)
- Reconcile error rate by phase

## Status Conditions

Use `kubectl` to check the health of a FailoverService:

```bash
kubectl get failoverservice my-service -o jsonpath='{.status.conditions}' | jq
```

| Condition | Healthy Value | Description |
|-----------|--------------|-------------|
| `ServiceReady` | `True` | Managed Service is correctly configured. |
| `RemoteSynced` | `True` | Remote cluster state matches local. |
| `TransitionInProgress` | absent | No transition is running (condition is removed when idle). |
| `ActionFailed` | absent | No actions have failed (condition is removed on completion). |
| `ConnectionsKilled` | `True` (during transition) | All agents acknowledged kill signals. |

## Logs

The controller uses structured logging via `controller-runtime`. Key log messages to watch for:

```bash
# Follow controller logs
kubectl logs -n k8s-failover-manager-system -l control-plane=controller-manager -f
```

| Message | Level | Meaning |
|---------|-------|---------|
| `"beginning transition"` | Info | A failover/failback transition has started. |
| `"transition complete"` | Info | A transition finished successfully. |
| `"action failed"` | Error | An action failed during a transition. |
| `"connection kill timeout"` | Error | Not all agents acknowledged within 60 seconds. |
| `"remote sync conflict"` | Warning | Local and remote states disagreed; conflict was resolved. |
| `"cluster IDs are empty"` | Warning | Cluster IDs are not set; conflict resolution may be unpredictable. |
| `"cluster IDs are identical"` | Warning | Both clusters have the same ID; change one. |
