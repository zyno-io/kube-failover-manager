# Actions

Actions are ordered hooks that run before and after traffic switching during a failover or failback transition. They allow you to coordinate complex workflows like draining databases, promoting replicas, scaling workloads, and sending notifications.

## Action Types

Each action must specify exactly one of the five action types:

### HTTP

Makes an HTTP request to a URL. Useful for webhooks, drain endpoints, and API calls.

```yaml
- name: drain-primary
  http:
    url: "http://mysql-primary:9090/drain"
    method: POST
    headers:
      Content-Type: "application/json"
      Authorization: "Bearer token123"
    body: '{"graceful": true}'
```

| Field | Default | Description |
|-------|---------|-------------|
| `url` | *required* | Target URL |
| `method` | `GET` | HTTP method |
| `headers` | `{}` | Request headers |
| `body` | `""` | Request body |
| `timeoutSeconds` | `30` | HTTP request timeout (minimum 1) |

**Behavior:**
- Configurable timeout per request (default 30 seconds)
- Transport errors (DNS failures, connection refused) trigger controller-level retries (default 5 attempts, 5-second interval — customizable per-action)
- Non-2xx status codes are treated as action failures (no automatic retry)
- Synchronous — completes immediately

### Job

Creates a Kubernetes Job to run arbitrary workloads. Ideal for database migrations, data synchronization, or any task requiring specific tooling.

```yaml
- name: promote-replica
  job:
    image: "mysql:8.0"
    serviceAccountName: mysql-admin
    script: |
      mysql -h localhost -e "STOP REPLICA; RESET REPLICA ALL;"
    activeDeadlineSeconds: 120
    maxRetries: 2
```

| Field | Default | Description |
|-------|---------|-------------|
| `image` | — | Container image for an explicitly configured Job |
| `template` | — | Built-in Job template |
| `command` | — | Command array. If both `command` and `script` are set, `script` takes precedence. |
| `args` | `[]` | Arguments for the image entrypoint or selected command |
| `script` | — | Shell script (wrapped in `/bin/sh -c`). Takes precedence over `command`. |
| `env` | — | Map of string values, or an ordered list of Kubernetes environment variables with `valueFrom` support |
| `runAsUser` | image default | Positive numeric UID for a Job in a Restricted namespace. Enables non-root execution, RuntimeDefault seccomp, no privilege escalation, and drops all capabilities. |
| `workingDir` | image default | Absolute working directory inside the container |
| `fileMounts` | `[]` | Secret, ConfigMap, or existing PVC mounts keyed by absolute `mountPath` |
| `serviceAccountName` | `""` | Service account for the Job's pod |
| `automountServiceAccountToken` | account default | Set to `false` for jobs that do not use the Kubernetes API |
| `activeDeadlineSeconds` | `300` | Maximum runtime before the Job is terminated |
| `maxRetries` | `0` | Number of retries on failure (0–10) |

**Behavior:**
- Asynchronous — the controller creates the Job and polls for completion every 30 seconds (as a safety fallback; Job status changes also trigger reconciles automatically)
- Idempotent — checks for existing Jobs before creating (safe across controller restarts)
- Job names include a `transitionID` (Unix nanosecond timestamp) to prevent collisions between transitions
- Jobs are cleaned up (deleted with background propagation) after the transition completes
- The Job gets an `OwnerReference` pointing to the `FailoverService` (pods are owned by the Job via the Kubernetes Job controller)

Secret and ConfigMap references resolve in the Job's namespace. Set `items`
to select keys and their relative file names. Keep literal credentials out of
action definitions and restrict who can author Job actions in namespaces that
contain privileged service accounts or Secrets.

Jobs run in the profile's namespace on the cluster named by
`spec.coordinatorClusterID`. With a legacy uncoordinated profile, each
controller executes its local hooks on its own cluster. The site named by
a planned switchover is the destination for service traffic.

Use a map for literal environment strings, for example
`env: { MODE: verify, LOG_LEVEL: info }`. Kubernetes expands references
to earlier variables in list order. Use the list form when order or a
`valueFrom` reference matters.

#### Built-in SQL Jobs

```yaml
- name: verify
  job:
    template: postgres/verify
    runbookConfigMap: postgres-runbook
    accessSecret: primary-sql-access
    serviceAccountName: postgres-handoff
```

The planned SQL templates are `postgres/handoff`, `postgres/verify`,
`pxc/handoff`, and `pxc/verify`. Configure the release-pinned helpers image
once on the controller using Helm's `failoverConfig.helpersImage`. KFM
selects the command, supplies the operation's source and target, and
mounts the supplied ConfigMap at `/runbook` and Secret at `/access`.
The profile selects the inventory, access Secret, and local service
account. The templates run on the failover-site coordinator in both
directions.

The handoff step fences writers and transfers the role. The verification
step writes a marker, checks reverse replication, and reopens target
admission. The default Job deadline is 30 minutes. PostgreSQL verification
gets one Job retry by default. KFM records the helpers image in the
accepted operation's configuration digest so a controller update cannot
change the helper between steps.

#### Vultr reserved IPs

Use the published `ghcr.io/zyno-io/kube-failover-manager-helpers` image
pinned by digest. It includes the Vultr executable, SQL handoff tools, and the
Python NATS client used by mounted JetStream scripts. Select the Job's
executable with `command`. Create a ConfigMap containing
`reservation.json` with `reservationID`, `region`, and the exact
`prefix` (for example, a reserved IPv4 address with `/32`). Provision
`vultr-credentials` through the normal Secret delivery path.

```yaml
- name: verify-reserved-ip
  required: true
  job:
    image: ghcr.io/zyno-io/kube-failover-manager-helpers@sha256:<digest>
    command: [/vultr-reserved-ip]
    automountServiceAccountToken: false
    workingDir: /inputs
    args: [-config, reservation.json]
    activeDeadlineSeconds: 60
    fileMounts:
      - mountPath: /inputs
        configMap:
          name: router-reservation
          items:
            - key: reservation.json
              path: reservation.json
      - mountPath: /run/vultr
        secret:
          secretName: vultr-credentials
          items:
            - key: token
              path: token
```

Verification is read-only by default. Use it to confirm the provider ID, region,
address family, and exact prefix of an existing unattached reservation.

To allocate at activation, use a stable, account-unique label for each
service address. Replace `reservationID` and `prefix` in the mounted JSON with
an allocation object.

```json
{
  "region": "atl",
  "allocation": {"label": "s24-vatl-example-v4", "ip_type": "v4"}
}
```

The adapter reuses a unique matching reservation in the declared region and
address family. To create a missing reservation, add `-allocate`, set
`automountServiceAccountToken: true`, and select a dedicated service account
with a namespace Role granting only `create` on ConfigMaps. Run all attempts
for a label from the same cluster and dedicated namespace. The ConfigMap
authorizes one create request and persists independently of the Job. If the
result is ambiguous and inventory stays empty, confirm the outcome with
Vultr before clearing the claim.

Successful verification returns the `reservationID`, `region`, and `prefix`.
The adapter rejects reservations with an API instance attachment. A separate
action should route the prefix to the ready service and announce it through
Vultr BGP. Verify external delivery before publishing DNS. During teardown,
withdraw and verify the route before releasing a temporary reservation.

Add `-ipv4` to the Job arguments when its direct IPv4 egress address is on the
Vultr API allowlist.

### Scale

Scales a Deployment or StatefulSet to a target replica count. Useful for scaling down workers on the old primary or scaling up on the new primary.

```yaml
- name: scale-down-workers
  scale:
    kind: Deployment
    name: mysql-workers
    replicas: 0
```

| Field | Default | Description |
|-------|---------|-------------|
| `kind` | *required* | `Deployment` or `StatefulSet` |
| `name` | *required* | Name of the resource |
| `replicas` | *required* | Target replica count |
| `waitReady` | `false` | If true, wait for all replicas to become ready after scaling |
| `timeoutSeconds` | `300` | Timeout for the waitReady check (minimum 1). Only used when `waitReady: true`. |

**Behavior:**
- Updates the scale subresource
- If `waitReady: false` (default), completes immediately after scaling
- If `waitReady: true`, polls until all replicas are ready or `timeoutSeconds` is exceeded
- Fails if the target resource doesn't exist

### WaitReady

Waits for a Deployment or StatefulSet to become fully ready. Typically used after a `scale` action.

```yaml
- name: wait-workers-ready
  waitReady:
    kind: Deployment
    name: mysql-workers
    timeoutSeconds: 120
```

| Field | Default | Description |
|-------|---------|-------------|
| `kind` | *required* | `Deployment` or `StatefulSet` |
| `name` | *required* | Name of the resource |
| `timeoutSeconds` | `300` | Maximum time to wait |

**Behavior:**
- Asynchronous — polls every 5 seconds until ready
- Ready means: `ReadyReplicas == UpdatedReplicas == AvailableReplicas == desired replicas` and `ObservedGeneration == Generation`
- Times out with a failure if not ready within `timeoutSeconds`

### WaitRemote

Waits for the remote cluster to reach a specific phase or complete a specific action during its transition. This enables coordinated multi-cluster transitions where one cluster waits for the other before proceeding.

```yaml
- name: wait-for-remote-preactions
  waitRemote:
    phase: UpdatingResources
    connectTimeoutSeconds: 10
    actionTimeoutSeconds: 300
```

Or wait for a specific named action on the remote cluster:

```yaml
- name: wait-for-remote-drain
  waitRemote:
    actionName: drain-primary
    actionTimeoutSeconds: 600
```

| Field | Default | Description |
|-------|---------|-------------|
| `phase` | — | Wait for the remote to reach or pass this phase. One of: `""` (idle), `ExecutingPreActions`, `UpdatingResources`, `FlushingConnections`, `ExecutingPostActions`. Use `""` to wait for the remote to return to idle (i.e. complete its transition). |
| `actionName` | — | Wait for a named action on the remote to succeed. |
| `connectTimeoutSeconds` | `10` | Timeout for connecting to the remote cluster (minimum 1). |
| `actionTimeoutSeconds` | `300` | Timeout for waiting for the condition to be met (minimum 1). |

Exactly one of `phase` or `actionName` must be set.

**Behavior:**
- Asynchronous — polls the remote cluster's `FailoverService` status until the condition is met
- Phase mode: uses phase ordering (Idle < ExecutingPreActions < UpdatingResources < FlushingConnections < ExecutingPostActions) to determine if the remote has reached or passed the target phase
- ActionName mode: searches the remote's `preActionResults` and `postActionResults` for a matching action name with status `Succeeded` or `Skipped`
- Fails if the remote action has status `Failed`
- Uses the local transition's start time to correlate with the remote transition, preventing false positives when the remote hasn't started yet
- Times out if the condition is not met within `actionTimeoutSeconds`

## Per-Action Retry Settings

In addition to type-specific fields, every action supports these optional fields for controlling retry behavior:

| Field | Default | Description |
|-------|---------|-------------|
| `maxRetries` | `5` | Maximum number of retry attempts (0–50). Set to 0 to disable retries. |
| `retryIntervalSeconds` | `5` | Seconds between retry attempts (1–300). |
| `ignoreFailure` | `false` | Continue the transition even if this action fails. |

These apply to all action types and override the controller's default retry settings.

## Pre-Actions vs Post-Actions

Actions are organized into two groups per transition direction:

```yaml
spec:
  primaryCluster:
    onFailover:
      preActions:   # Run BEFORE traffic switches
        - ...
      postActions:  # Run AFTER traffic switches and connections are flushed
        - ...
    onFailback:
      preActions:
        - ...
      postActions:
        - ...
```

**Pre-actions** run before the Service is updated and connections are killed. Use them for:
- Draining the old primary
- Promoting a replica on the failover cluster
- Preparing the new primary for traffic

**Post-actions** run after traffic has switched and connections have been flushed. Use them for:
- Scaling down workers on the old primary
- Sending notifications
- Cleaning up temporary resources

## Ignoring Failures

By default, a failed action halts the transition. Set `ignoreFailure: true` to continue even if the action fails:

```yaml
- name: notify-slack
  http:
    url: "https://hooks.slack.com/services/XXX"
    method: POST
    body: '{"text":"Failover complete"}'
  ignoreFailure: true
```

Failed actions with `ignoreFailure: true` are recorded as `Skipped` in the transition status.

## Execution Order

Actions within a group (pre or post) are executed **sequentially** in the order they appear in the spec. The controller processes one action at a time, persisting its state before and after execution.

## Action Results

Each action's progress is tracked in `status.transition.preActionResults` or `status.transition.postActionResults`:

| Status | Meaning |
|--------|---------|
| `Pending` | Not yet started |
| `Running` | Currently executing |
| `Succeeded` | Completed successfully |
| `Failed` | Failed (transition halted unless `ignoreFailure: true`) |
| `Skipped` | Failed but `ignoreFailure: true` was set |

## Cluster-Specific Actions

Actions are defined per-cluster, so each cluster can have different transition hooks:

```yaml
spec:
  primaryCluster:
    onFailover:
      preActions:
        - name: drain-primary
          http:
            url: "http://mysql-primary:9090/drain"
            method: POST
  failoverCluster:
    onFailover:
      preActions:
        - name: promote-replica
          job:
            image: "mysql:8.0"
            script: "mysql -e 'STOP REPLICA; RESET REPLICA ALL;'"
```

The controller only executes actions defined for its own cluster role (primary or failover), as set by `failoverConfig.clusterRole` in the Helm values.

## Retry Behavior

All action types support per-action `maxRetries` and `retryIntervalSeconds` to override the defaults.

- **HTTP actions**: Transport errors are retried (default 5 attempts, 5-second intervals). Non-2xx responses are not retried.
- **Job actions**: Retries are controlled by the Job's `maxRetries` field (Kubernetes `backoffLimit`). The controller polls until the Job succeeds, fails, or exceeds `activeDeadlineSeconds`. Controller-level requeue uses a 30-second interval.
- **Scale actions**: Transient API errors are retried. If `waitReady: true`, polls until ready or `timeoutSeconds`.
- **WaitReady actions**: Polls until ready or timeout. No retry — it either converges or times out.
- **WaitRemote actions**: Polls until the remote condition is met or `actionTimeoutSeconds` is exceeded.
