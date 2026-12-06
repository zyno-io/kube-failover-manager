# Migrate to the KFM API group

KFM uses `kfm.zyno.io/v1alpha1` for `FailoverService` and
`FailoverEvent`. Kubernetes stores the new group and
`k8s-failover.zyno.io/v1alpha1` under different resource identities.
Installing the new CRDs leaves the old objects in their original group.

## Prepare

1. Install the new CRDs alongside the old CRDs. Keep the current controller
   and clients on the old group. Check that each new CRD is Established.
2. Update the declarative sources to reference the new API group, including
   RBAC, watches, admission, the console, and every peer's credentials.
   Pause any GitOps reconciliation that could create or prune either set of
   profiles during the copy.
3. Quiesce operations across the whole cluster pair. Check every profile
   for an idle transition and the absence of a pending request. Stop the old
   controller and console before taking the final snapshot. If a profile
   uses delegated publication, verify the aliases are stable at the last
   verified writer.

## Copy data and transfer ownership

1. Back up both old resource sets per cluster. Treat the backup as sensitive
   because operation tokens appear in the resources.
2. Create new-group profiles with the same names, namespaces, specs,
   annotations, and labels. Omit server-managed identity and version fields.
   Restore status through the status subresource. Preserve operation
   tokens, completed requests, and active generations. Adjust Kubernetes
   observed-generation fields to the new object's generation.
3. Copy events with their specs and status. In each owner reference, map
   the old profile to the corresponding new group and UID. Inventory
   dependent Services, EndpointSlices, Jobs, and other owner references
   before making any deletion. Transfer those dependencies to the new
   owner before retiring their old owners. Keep delegated alias and gate
   annotations as they are.
4. Compare every new profile and event to its source. Confirm the verified
   active sites and aliases agree on both clusters. Check that the new
   controller can read and update the new group and that its first
   reconciliation produces zero unintended resource or DNS changes.
5. Start the updated console and resume GitOps with the new manifests.
   Verify profile state, permissions, operation history, and the path to
   the peer cluster before accepting new operations.

## Roll back or retire

Until the first operation using the new group, recover by quiescing its
controller and console, switching dependent ownership back to the saved
old UIDs, and restoring the old reconciler and declarative inputs. After
an operation, reconcile live writer state and transfer the new state and
history before any reversal.

Once the rollback checkpoint has passed, confirm the old resources own no
live dependencies. Remove their KFM finalizers and retire the old CRDs
only after reviewing the backup and migration evidence. Existing metadata
keys with the former prefix still mark ownership and delegation.
