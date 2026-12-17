# Worker autoscaling

KFM can act as the external gRPC cloud provider for upstream Kubernetes
Cluster Autoscaler (CA) on self-managed Talos clusters. CA simulates Pod
placement and handles Kubernetes eviction. The KFM worker autoscaler owns
the elastic worker inventory, Vultr instances, worker admission, and
provider teardown. Run one pair in each Edge or Trusted cluster on
permanent management nodes with dedicated capacity and API access.

The Helm deployment is disabled by default. Use the design on a disposable
cluster first. Required production inputs include the pinned image and
ISO, an independent source of rendered worker configs, authenticated
maintenance enrollment, and tested worker network policies. Deploy CA
separately under the cluster's platform configuration.

## Configure a pool

Each pool represents one Vultr plan and one homogeneous scheduling
template. Separate Edge and Trusted clusters through their cluster IDs,
VPCs, credentials, and configuration. Initial tested instance sizes were
`vc2-4c-8gb` for Edge and `vc2-6c-16gb` for Trusted. Set CPU, memory,
ephemeral storage, and Pod slots from measured capacity and allocatable
values. Include the labels and steady-state taints needed by scheduler
simulation. Reserve CPU, memory and Pod slots on permanent nodes for KFM,
CA, DNS, CNI, credential delivery and first-wave recovery Jobs.

Supply `pools.json` in the ConfigMap selected by
`workerAutoscaler.poolsConfigMap`. This is an example for a disposable
IPv4 Edge pool. Substitute the IDs, digest and measured resource values.
The max worker budget includes unconfirmed create and delete requests.

```json
{
  "clusterID": "atl-edge-lab",
  "maxWorkers": 3,
  "maxBooting": 1,
  "pauseGrowth": false,
  "pauseRemoval": true,
  "pools": [{
    "id": "edge-8g-v1",
    "provider": "vultr",
    "region": "atl",
    "plan": "vc2-4c-8gb",
    "vpcID": "<disposable Edge VPC UUID>",
    "firewallGroupID": "<restricted firewall UUID>",
    "isoID": "<pinned Talos Vultr ISO UUID>",
    "privateCIDR": "10.70.20.0/24",
    "min": 0,
    "max": 3,
    "bootTimeoutSeconds": 600,
    "minAgeSeconds": 600,
    "workerConfigSHA256": "<SHA-256 of edge-8g-v1.yaml>",
    "capacity": {"cpu":"4","memory":"8Gi","ephemeral-storage":"150Gi","pods":"110"},
    "allocatable": {"cpu":"3950m","memory":"7Gi","ephemeral-storage":"140Gi","pods":"110"},
    "labels": {"kubernetes.io/arch":"amd64","kubernetes.io/os":"linux"},
    "infrastructureDaemonSets": ["kube-system/cilium"]
  }]
}
```

For Vultr block storage, configure `csi` with `driver`, `topologyKey`,
`topologyValue`, and `volumeLimit`. Include the matching topology value in
`labels` and the CSI node DaemonSet in `infrastructureDaemonSets`. The
Atlanta lab observed `block.csi.vultr.com`, `region=ATL` and 11
attachments per worker. Verify those values against your pinned driver.
Test CA's storage-aware fit with the CSI implementation and pool at zero.

Create an independently retained inventory ConfigMap, then set
`workerAutoscaler.inventoryConfigMap` to its name. Initialize the
`inventory.json` key once with
`{"clusterID":"atl-edge-lab","machines":[]}`. Back it up. Avoid a GitOps
owner that continually restores the bootstrap value. Never create a new
empty ledger over existing instances. Pool IDs and profile revisions bind
worker ownership. For a new plan, image, VPC, or scheduling template, add a
new pool ID and retain the old profile while its workers are retired.
Changing the min and max does not change the profile revision. Set the pool
minimum for warm headroom. Start below the measured worker budget and set
CA to enforce the minimum.

## Enroll workers

The Vultr driver creates each instance using the approved VPC, firewall,
plan, and pinned Talos Vultr ISO. It commits a unique machine request before
the create call. If the result is lost, it looks up that request by its
provider label and ownership tags. A create whose outcome is unknown stays
in the ledger and counts toward the budget. Investigate provider inventory
and audit history before accepting an orphan or discarding a request.

Mount a scoped Vultr API token as the `token` key in
`workerAutoscaler.vultrTokenSecret`. Limit Vultr IAM permissions to the
worker instances, their VPC and ISO operations, and read-only block storage
inventory. Restrict maintenance access to the private bootstrap path.

Render a Talos worker config using your shared Talos inputs. Use an
installer matching the Vultr ISO and release, the target cluster's
endpoint, and the correct install disk. The base config should contain
exactly one worker config and omit a per-instance hostname. Mount it as
`<pool-id>.yaml` in the Secret selected by `workerAutoscaler.workerConfigsSecret`.
The file digest binds it to the pool. Never put cluster join material in
instance user data or a reusable image.

### Automatic WireGuard enrollment

Set `disablePublicIPv4: true` on every pool using this mode. Give each
worker one VPC attachment on `eth1`. Pin the controller to the permanent
node whose private VPC address is reachable from those worker subnets.
The chart exposes the userspace WireGuard listener through a UDP NodePort on
the endpoint node. The Service uses a local traffic policy and the pod can
run in a restricted namespace. Enable UDP NodePort support in the cluster,
select an available port in the API server's NodePort range, and allow it in
the workload's namespace policy. Choose a port outside the NodePort range.

```yaml
workerAutoscaler:
  nodeSelector:
    kubernetes.io/hostname: management-node
  wireGuardEnrollment:
    enabled: true
    hostIP: 10.70.20.4
    port: 31871
    tunnelSubnet: 10.70.21.0/30
    seedSecret: edge-worker-enrollment
```

Use an unused private IPv4 /30 and mount 32 random bytes as the
Secret's `seed` key. Keep it available across restarts and handle any
pending enrollment records before rotating it. Restrict TCP 50000 to
the bootstrap path and UDP enrollment access to worker VPCs.

KFM records the worker address, boot-data digest and deadline before
writing request-specific WireGuard credentials and the assigned private
VPC address to provider user data. It verifies the mounted ISO and
reboots the VM to load the profile. Each probe opens a temporary peer,
reads the Talos maintenance public-key fingerprint, and closes the peer.
KFM records the fingerprint before applying the worker config with the
pinned key and private VPC address.

KFM retries clearing the scoped user data after apply, expiry, or accepted
worker removal. The peer expires at the boot deadline or after 15 minutes,
whichever comes first. A failed cleanup holds admission or removal.
KFM preserves unrelated user data and surfaces the conflict for
reconciliation. Keep this enrollment mode available until its pending
records have been revoked.

### External attestation issuer

The trusted enrollment authority publishes `attest-<machine-name>` in the
autoscaler namespace. It must derive the maintenance certificate's
base64-encoded SHA-256 public key fingerprint through an authenticated
out-of-band path for the exact Vultr VM. This chart supplies the consumer
of that attestation. Restrict who may create these ConfigMaps and prevent
ordinary Pods from accessing instance metadata and the maintenance
network. A first connection to an unauthenticated maintenance service is
insufficient evidence. The `attestation.json` key contains:

```json
{
  "requestID": "<inventory machine ID>",
  "instanceID": "<Vultr UUID>",
  "privateAddress": "<provider-observed VPC address>",
  "poolRevision": "<inventory revision>",
  "fingerprint": "<base64-encoded maintenance public-key SHA-256>",
  "expires": "<RFC3339 time within 15 minutes>"
}
```

KFM delivers the config with the verified fingerprint, installs the pool
labels and startup taint, and checks the Node's name, UID, private IP and
placement. After the initial registration it detaches the ISO and waits for
a different boot ID, Node Ready, the Pod CIDR, and configured infrastructure
DaemonSets and CSI registration. Configure each required infrastructure
DaemonSet to tolerate `kfm.zyno.io/worker-startup:NoSchedule`. For Vultr
pools with CSI enabled, KFM publishes the verified instance ID and region
as `instance-id` and `region` labels in the
`kfm.zyno.io.node-restriction.kubernetes.io` namespace after disk boot.
A private CSI node plugin can use those labels with the matching
`spec.providerID` before registering. Enable the Kubernetes Node authorizer
and NodeRestriction admission plugin to protect the labels from kubelet
writes. KFM clears the startup taint after the CSI registration and other
readiness checks pass. Add routing, registry, network isolation and
workload probes to cluster commissioning before enabling production growth.

## Connect Cluster Autoscaler

Use CA matching your Kubernetes minor release. Configure
`--cloud-provider=externalgrpc`, `--cloud-config=<file>`,
`--startup-taint=kfm.zyno.io/worker-startup`, and
`--enforce-node-group-min-size=true`. The cloud-config file contains the
internal Service address as `address` and absolute paths for `cert`, `key`
and `cacert`. Use a dedicated client certificate whose URI SAN equals
`workerAutoscaler.clientIdentity`. KFM requires mTLS, verifies the exact
URI, and reads its server `tls.crt`, `tls.key` and client CA `ca.crt`
from `workerAutoscaler.tlsSecret`. Restrict Service ingress to CA and place
both deployments on protected permanent capacity. Restart the relevant
deployment after changing configuration or certificates.

Start with `--scale-down-enabled=false`. After qualifying scale-up, set
`--scale-down-utilization-threshold=0` for empty-worker reclamation,
`--max-scale-down-parallelism=1`,
`--cordon-node-before-terminating=true`, and
`--daemonset-eviction-for-empty-nodes=false`. Set
`--daemonset-eviction-for-occupied-nodes=false` before qualifying occupied
drains. Keep the allowlisted infrastructure DaemonSets running on a node
until Kubernetes unmounts and detaches its workload volumes. Cluster
Autoscaler defaults to evicting DaemonSet Pods on occupied nodes, which
can remove the CSI node plugin before the kubelet finishes unmounting.
Keep occupied draining disabled until the relevant Pod disruption,
termination, local data and storage paths pass staging tests. Treat CA's
scale-down switch as the control for stopping eviction. `pauseRemoval` stops KFM from issuing
provider deletions. `pauseGrowth` stops KFM from committing new requests or
starting queued creates.

KFM queues accepted removals and processes one provider deletion at a
time. After CA drains a worker, KFM rechecks its Node UID, provider ID, cordon,
readiness, pool floor and protection annotation. Only named, currently
owned infrastructure DaemonSet Pods and terminal Pods with confirmed
container exits may remain. KFM also checks
Kubernetes VolumeAttachments and Vultr block inventory. It waits for
Vultr-confirmed instance absence before deleting the Kubernetes Node with
a UID precondition. Kubernetes owns Pod termination policy. Workload PVCs
and their reclaim policies remain with the storage stack.

Inspect the inventory and controller logs for pending, blocked, admitted
or deleting workers. Vultr HTTP 401 and 403 responses to an instance create
requeue the request with a one-minute delay. After a known instance exceeds
its boot deadline, CA can reclaim it by provider ID if it has never registered a Kubernetes
Node, has no Pods targeting its name, and has no Kubernetes or provider
volume attachments. A late registration or uncertain provider create
requires operator reconciliation before releasing the reservation. A lost gRPC increase response has
no request identifier in CA's protocol. Use CA's fresh target size on the
next scheduling loop and keep pool and site budgets explicit.

## Scale notifications

The worker autoscaler logs `Worker scaling completed` with the cluster,
pool, worker name, and direction. Scale-up is recorded after a worker
is admitted and its Ready inventory state is saved. Scale-down is recorded
after the provider confirms instance removal, Kubernetes accepts Node
deletion, and KFM removes the worker from inventory.

For one Slack message per completed worker change, invite a bot with
`chat:write` to the destination channel. Store its token under the `token`
key in an existing Secret in the worker autoscaler's namespace. Configure
the channel ID and Secret name in the Helm values.

```yaml
workerAutoscaler:
  slack:
    enabled: true
    channelId: C0123456789
    tokenSecret: kfm-worker-slack
```

The controller reads the mounted token for each post. A separate sender
uses a bounded in-memory queue and five-second HTTP timeout. Delivery
is best effort, so Slack failures, restarts, or queue overflow can lose a
message. See controller logs for the lifecycle event and delivery errors.
The sender observes Slack's rate-limit delay before sending the next message.

For grouped Grafana notifications, use the lifecycle logs when they are
collected in Loki. The Cluster Autoscaler counters
`cluster_autoscaler_scaled_up_nodes_total` and
`cluster_autoscaler_scaled_down_nodes_total` measure aggregate activity when
scraped. Grafana can route alerts to a Slack contact point.
[Grafana Slack contact point](https://grafana.com/docs/grafana/latest/alerting/configure-notifications/manage-contact-points/integrations/configure-slack/)
