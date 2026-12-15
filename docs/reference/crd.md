# CRD Specification

**API Group:** `kfm.zyno.io`
**Version:** `v1alpha1`
**Kind:** `FailoverService`

## Spec

### FailoverServiceSpec

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `serviceName` | `string` | Yes | Name of the managed Kubernetes Service. Immutable after creation. Must be a valid DNS label. |
| `ports` | `[]ServicePort` | Yes | Port definitions for the managed Service. |
| `failoverActive` | `bool` | No | The failover toggle. Set to `true` to activate failover, `false` to restore primary. Defaults to `false`. |
| `primaryCluster` | `ClusterTarget` | Yes | Configuration for the primary cluster side. |
| `failoverCluster` | `ClusterTarget` | Yes | Configuration for the failover cluster side. |

### ServicePort

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `name` | `string` | Yes | — | IANA service name for the port. |
| `port` | `int32` | Yes | — | Port number (1–65535). |
| `protocol` | `string` | No | `TCP` | Protocol: `TCP`, `UDP`, or `SCTP`. |

### ClusterTarget

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `primaryModeAddress` | `string` | Yes | Address used when `failoverActive: false`. Can be a DNS name or IP address. |
| `failoverModeAddress` | `string` | Yes | Address used when `failoverActive: true`. Can be a DNS name or IP address. |
| `onFailover` | `TransitionActions` | No | Actions to run when transitioning to failover. |
| `onFailback` | `TransitionActions` | No | Actions to run when transitioning back to primary. |

### TransitionActions

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `preActions` | `[]FailoverAction` | No | Actions run before traffic switches. |
| `postActions` | `[]FailoverAction` | No | Actions run after traffic switches and connections are flushed. |

### FailoverAction

Exactly one of `http`, `job`, `scale`, or `waitReady` must be set.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | `string` | Yes | Unique name for the action. |
| `ignoreFailure` | `bool` | No | If `true`, the transition continues even if this action fails. Default `false`. |
| `http` | `HTTPAction` | — | HTTP request action. |
| `job` | `JobAction` | — | Kubernetes Job action. |
| `scale` | `ScaleAction` | — | Scale Deployment/StatefulSet action. |
| `waitReady` | `WaitReadyAction` | — | Wait for readiness action. |

### HTTPAction

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `url` | `string` | Yes | — | Target URL. |
| `method` | `string` | No | `GET` | HTTP method. |
| `headers` | `map[string]string` | No | `{}` | Request headers. |
| `body` | `string` | No | `""` | Request body. |

### JobAction

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `cluster` | `Primary\|Failover` | Yes | — | Site where Kubernetes creates the Job. |
| `image` | `string` | One of image or template | — | Container image. |
| `template` | `string` | One of image or template | — | Built-in Job template. |
| `command` | `[]string` | No | — | Command array. If both `command` and `script` are set, `script` takes precedence. |
| `script` | `string` | No | — | Shell script (wrapped in `/bin/sh -c`). Takes precedence over `command` if both are set. |
| `env` | `[]EnvVar` | No | `[]` | Up to 1,024 environment variables. Set a literal `value` or use `valueFrom` to select a Secret or ConfigMap key. |
| `serviceAccountName` | `string` | No | `""` | Service account for the Job's pod. |
| `args` | `[]string` | No | — | Container command arguments. |
| `runAsUser` | `integer` | No | image default | Positive UID. Applies Restricted Pod Security settings. |
| `workingDir` | `string` | No | image default | Absolute working directory. |
| `fileMounts` | `[]JobFileMount` | No | — | Each unique absolute mount path selects one same-namespace Secret, ConfigMap, or existing PVC. Secret and ConfigMap mounts are read-only. A PVC specifies `claimName` and can set `readOnly: true`. For writable claims, `runAsUser` also supplies the Pod's filesystem group. |
| `automountServiceAccountToken` | `bool` | No | account default | Override token injection for the Job pod. |
| `activeDeadlineSeconds` | `int64` | No | `300` | Maximum runtime before the Job is terminated. |
| `maxRetries` | `int32` | No | `0` | Number of retries on failure (0–10). Maps to Kubernetes `backoffLimit`. |

### ScaleAction

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `kind` | `string` | Yes | `Deployment` or `StatefulSet`. |
| `name` | `string` | Yes | Name of the resource. |
| `replicas` | `int32` | Yes | Target replica count. |

### WaitReadyAction

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `kind` | `string` | Yes | — | `Deployment` or `StatefulSet`. |
| `name` | `string` | Yes | — | Name of the resource. |
| `timeoutSeconds` | `int32` | No | `300` | Maximum time to wait for readiness. |

## Status

### FailoverServiceStatus

| Field | Type | Description |
|-------|------|-------------|
| `observedGeneration` | `int64` | The generation most recently observed by the controller. |
| `activeCluster` | `string` | Which cluster is currently serving traffic (`primary` or `failover`). |
| `activeGeneration` | `int64` | Monotonically increasing counter, incremented on each completed transition. Used for conflict resolution in multi-cluster sync. |
| `lastTransitionTime` | `Time` | Timestamp of the last completed transition. |
| `lastKnownFailoverActive` | `*bool` | The last known value of `spec.failoverActive`. Used to detect transitions. |
| `clusters` | `[]ClusterStatus` | Per-cluster observability. |
| `remoteState` | `RemoteState` | Last-known state of the remote cluster. |
| `transition` | `TransitionStatus` | In-flight transition state. Empty when idle. |
| `conditions` | `[]Condition` | Standard Kubernetes conditions. |

### TransitionStatus

| Field | Type | Description |
|-------|------|-------------|
| `phase` | `string` | Current phase: `ExecutingPreActions`, `UpdatingResources`, `FlushingConnections`, `ExecutingPostActions`, or empty (idle). |
| `targetDirection` | `string` | Either `"failover"` or `"failback"`. |
| `transitionID` | `string` | Unique ID (Unix nanosecond timestamp). |
| `currentActionIndex` | `int` | Index of the current action being executed. |
| `preActionResults` | `[]ActionResult` | Status of each pre-action. |
| `postActionResults` | `[]ActionResult` | Status of each post-action. |
| `startedAt` | `Time` | When the transition started. |
| `oldAddressSnapshot` | `string` | The address that was active before the transition. Captured at transition start for crash safety. |
| `newAddressSnapshot` | `string` | The target address for the transition. Captured at transition start for crash safety. |
| `connectionKill` | `ConnectionKillStatus` | Connection kill progress. |

### ConnectionKillStatus

| Field | Type | Description |
|-------|------|-------------|
| `signalSent` | `bool` | Whether the kill signal has been sent. |
| `killToken` | `string` | Unique token for this kill operation, used to match ACKs. |
| `expectedNodes` | `[]string` | Node names that should ACK the kill. |
| `ackedNodes` | `[]string` | Nodes that have successfully ACKed. |
| `signaledAt` | `Time` | When the kill signal was sent. |

### ClusterStatus

| Field | Type | Description |
|-------|------|-------------|
| `clusterID` | `string` | Unique identifier for this cluster. |
| `appliedGeneration` | `int64` | The `activeGeneration` that this cluster has fully applied. |
| `lastAppliedTime` | `Time` | When this cluster last completed a transition. |
| `phase` | `string` | Current phase of this cluster's transition (empty when idle). |

### ActionResult

| Field | Type | Description |
|-------|------|-------------|
| `name` | `string` | Action name from spec. |
| `status` | `string` | `Pending`, `Running`, `Succeeded`, `Failed`, or `Skipped`. |
| `message` | `string` | Human-readable result message. |
| `startedAt` | `Time` | When this action started executing. |
| `completedAt` | `Time` | When this action finished. |
| `jobName` | `string` | Name of the Job created for job-type actions. |
| `retryCount` | `int` | How many transient errors have occurred for this action. |

### Conditions

| Type | Description |
|------|-------------|
| `ServiceReady` | The managed Service is correctly configured and points to the expected address. |
| `RemoteSynced` | The remote cluster's state matches the local cluster (only present when remote sync is configured). |
| `ConnectionsKilled` | All connection-killer agents have acknowledged the kill signal. |
| `TransitionInProgress` | A failover/failback transition is currently in progress. |
| `ActionFailed` | An action failed during the current transition. |

## Annotations

| Annotation | Description |
|------------|-------------|
| `k8s-failover.zyno.io/cluster-id` | Set by the controller to identify this cluster. Used for remote sync conflict resolution. |
| `k8s-failover.zyno.io/force-advance` | Set to `"true"` to force-advance past a stuck phase or action. The annotation is removed after processing. |

## kubectl Output

```
$ kubectl get failoverservice
NAME             SERVICE          FAILOVER ACTIVE   PHASE   ACTIVE CLUSTER   GENERATION   AGE
mysql-failover   mysql-dns-alias  false                      primary          1            5m
```

## Full Example

```yaml
apiVersion: kfm.zyno.io/v1alpha1
kind: FailoverService
metadata:
  name: mysql-failover
  namespace: default
spec:
  serviceName: mysql-dns-alias
  ports:
    - name: mysql
      port: 3306
      protocol: TCP
  failoverActive: false
  primaryCluster:
    primaryModeAddress: "mysql-primary.mysql.svc.cluster.local"
    failoverModeAddress: "192.168.50.60" # remote cluster; may be a LoadBalancer IP, NodePort, etc.
    onFailover:
      preActions:
        - name: drain-primary
          http:
            url: "http://mysql-primary.mysql.svc.cluster.local:9090/drain"
            method: POST
      postActions:
        - name: scale-down-workers
          scale:
            kind: Deployment
            name: mysql-workers
            replicas: 0
    onFailback:
      preActions:
        - name: scale-up-workers
          scale:
            kind: Deployment
            name: mysql-workers
            replicas: 3
        - name: wait-workers-ready
          waitReady:
            kind: Deployment
            name: mysql-workers
            timeoutSeconds: 120
  failoverCluster:
    primaryModeAddress: "10.20.30.40" # remote cluster; may be a LoadBalancer IP, NodePort, etc.
    failoverModeAddress: "mysql-failover.mysql.svc.cluster.local"
    onFailover:
      preActions:
        - name: promote-replica
          job:
            cluster: Failover
            image: "mysql:8.0"
            serviceAccountName: mysql-admin
            script: |
              mysql -h localhost -e "STOP REPLICA; RESET REPLICA ALL;"
            activeDeadlineSeconds: 120
            maxRetries: 2
      postActions:
        - name: notify-slack
          http:
            url: "https://hooks.slack.com/services/XXX"
            method: POST
            headers:
              Content-Type: "application/json"
            body: '{"text":"Failover complete"}'
          ignoreFailure: true
```

## Coordinated planned operations

Set `spec.coordinatorClusterID` to the designated controller's cluster ID on
a new `FailoverService` whose name matches its managed Service. Configure the
handoff hooks for that controller's role. The coordinator can run without a
peer kubeconfig. It owns the local DNS alias. If clients use an alias in
another cluster, coordinate its publication through the operation profile.
Use one authoritative resource per service, even when the action Jobs
contact services in both clusters.
The controller initially publishes the primary address. Verify the actual
primary and keep both site addresses stable before enrolling a service.

Read `status.operationToken` while the service is idle. Submit
`spec.operation` with that token, `mode: Planned`, and `target: Failover` or
`target: Primary`. Use a resource-version-checked update when submitting a
request. While a run is active, its request and action progress appear in
`status.transition`, and there is no valid token for another run. The next
token appears after the post-publication checks succeed. Reusing an already
consumed token has no effect. `status.lastCompletedOperation` records the
last completed handoff. `OperationAccepted` reports whether the submitted
request is running, completed, or rejected.

Pre-actions must fence the source and prove the destination is ready before
the managed Service changes. Post-actions verify the published path and any
remaining recovery checks. Keep action inputs immutable and side effects
safe to retry. Coordinated hooks cannot ignore failures or wait for a peer
controller. The coordinator rejects changes to the active profile and pauses
until the accepted profile is restored. A failed action retains the run and
its Job for investigation. A failed planned operation does not convert into
an emergency operation.
The standard best-effort connection flush is skipped for these runs. Use a
scoped pre-action or service-specific fence when client sockets must close.

A Job can carry bounded `podLabels` for workload-specific policies such as
mesh admission. Give Jobs only the credentials and network paths used by the
hand-off checks. Treat write access to action profiles as privileged.

The [Redis rehearsal](https://github.com/zyno-io/kube-failover-manager/tree/main/examples/redis-planned)
shows one disposable pair with Sentinel discovery.

### Emergency operations

List the intended recovery site under `spec.emergency.targets`. The
coordinator must run at that site. KFM can initialize its operation
slot, accept the operation, and publish a local Kubernetes Service or
delegated ExternalName aliases while the source Kubernetes API is down.
A delegated alias group needs a local alias at the recovery site.
The workflow has five mandatory Job definitions.

| Field | Job contract |
| --- | --- |
| `fenceSource` | Stop every possible source writer and verify the fence survives restart. Use an independently reachable management path. |
| `recordRecoveryPoint` | Read the target's durable recovery position and describe possible data loss. Write the result to `/dev/termination-log` as JSON. |
| `verifySourceFence` | After approval, verify the independent fence is still enforced. |
| `promoteTarget` | Recheck the source fence and exact approved position before promotion. Fail if the target can no longer promote from that point. |
| `verifyTarget` | Prove the promoted target can serve before KFM switches the managed addresses. |

For example, the recovery Job can write
`{"position":"timeline 3 at 0/16B8C50","possibleDataLoss":"Writes after this WAL position may be lost."}`
to its termination log before exiting successfully. Use a bounded,
non-secret position and disclosure. KFM reads the successful action
container's termination message from a Pod owned by the recovery Job.
A Job cannot claim multiple successful Pod reports as evidence.

Emergency Jobs receive `KFM_OPERATION_TOKEN`, `KFM_SOURCE_SITE`, and
`KFM_TARGET_SITE`. After approval they also receive the exact position
as `KFM_RECOVERY_POINT`. Keep Job inputs scoped to the provider or engine
operations they need. The profile defines these operations and their
verification. Run every Job at the recovery site with images, scripts,
credentials, and other dependencies available there. Establish and verify
the fence through an independent provider or management path that can
prevent the former writer from restarting. A failed or unanswered probe
does not prove fencing. Provision and test the adapters with the source API,
network, and database unavailable before enabling a workflow. Provider
changes and promotion must be safe to retry.

1. Submit `spec.operation` with `mode: Emergency`, the target, and the
   current idle token using a resource-version-checked update.
2. Wait for `RecoveryApprovalRequired`. Read the exact position,
   possible data loss, and ID from `status.transition.emergencyRecovery`.
3. Accept that exposure using a resource-version-checked update with
   `spec.emergencyApproval.operationToken` set to
   `status.transition.operation.token` and
   `spec.emergencyApproval.recoveryPointID` set to the recorded ID.
4. Check the final event, the verification Jobs, and the published
   service. An emergency takes the same one-operation slot as a planned
   run. A missing or mismatched approval leaves the request waiting.
   A terminal `verifyTarget` Job failure gets one new Job under the same operation
   and approved recovery point. The verification must be safe to repeat.
   KFM keeps the first attempt in `failedTargetVerification` and waits for the
   replacement Job before publishing the target. A second failure or a failure
   of any earlier Job halts the workflow. Emergency actions cannot be force-advanced.

KFM saves the approved point and action results to the FailoverEvent before
retiring the transition. If the controller restarts after committing the new
active site, it finishes the event from the saved evidence.

After target verification, KFM publishes local aliases and completes
the emergency operation. If the profile includes peer aliases,
`status.peerAliasesPending` stays set until KFM updates those
aliases to the verified target. KFM holds new operations while that
publication is pending and retains the profile if deletion is requested
before peer publication finishes. Keep the old writer fenced until its role and
the recovery path are independently verified, including after alias
catch-up.

### Delegated aliases

A coordinated profile can use `spec.aliases` to publish a group of existing
ExternalName Services. List each alias with its `name`, `cluster` (`Local` or
`Peer`), `primaryAddress`, and `failoverAddress`. All aliases live in the
FailoverService namespace on their respective clusters. Annotate each with
`k8s-failover.zyno.io/alias-owner` set to the FailoverService name. The backing
Services must already exist and their GitOps configuration must delegate the
live `spec.externalName` field.

To enroll another alias on an existing profile, create the delegated Service
at the verified serving target, then append it while the profile is idle.
Complete any pending operation or peer publication first. Keep the operation
request, existing aliases, and alias destinations intact during enrollment.
Wait for the controller to verify the whole group before requesting a switch.

Before the first request, all aliases must agree with primary. Idle
reconciliation reports drift and blocks new handoffs until the actual
datastore role and DNS are reconciled. During a handoff, the controller
validates all aliases, updates only their ExternalName values, and can
resume a partial publication. Keep client admission closed until the
post-actions verify the whole group. A group update spans multiple API
requests.

Use a peer kubeconfig with access to the listed Services when a group
includes peer aliases. Set `failoverConfig.disableRemoteSync: true` for
coordinated-only installs, so the peer credential only needs the scoped
permissions for alias publication.

For traffic selectors where both destinations can safely serve, set
`spec.allowDeferredPeerAliases: true` on a profile with both Local and Peer
aliases. Submit a Planned request with `spec.operation.deferPeerAliases: true`
when the peer API is unavailable. KFM verifies the local alias and runs the
local actions through completion. `status.peerAliasesPending` remains set
until KFM updates the peer aliases. KFM holds new requests while catching up.
Use the Emergency workflow with source fencing for shared datastores.
