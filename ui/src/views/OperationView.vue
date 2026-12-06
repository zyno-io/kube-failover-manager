<template>
    <div class="view">
        <PageHeader>
            <template #crumbs>
                <li><RouterLink :to="{ name: 'inventory' }">Services</RouterLink></li>
                <li>
                    <RouterLink :to="{ name: 'service', params: { namespace, name } }">{{ service?.label ?? `${namespace}/${name}` }}</RouterLink>
                </li>
                <li><RouterLink :to="{ name: 'timeline', params: { namespace, name } }">Operations</RouterLink></li>
                <li aria-current="page">{{ shortId(operationId) }}</li>
            </template>
            <template #title>Operation <code class="title-id">{{ shortId(operationId) }}</code></template>
            <template #meta>
                <StatusTag v-if="operation" :badge="operationStateBadge(operation.state)" />
                <StatusTag v-if="operation" :badge="modeBadge(operation.mode)" />
            </template>
        </PageHeader>

        <LoadingBlock v-if="!operation && !poller.error.value" label="Loading operation" />

        <template v-else-if="!operation && poller.error.value">
            <div v-if="poller.gone.value" class="card">
                <div class="card-body empty">
                    <h2>Operation not found</h2>
                    <p class="muted">
                        There is no operation <code>{{ shortId(operationId) }}</code> for this service. A request that was never recorded does not appear here.
                    </p>
                    <p><RouterLink :to="{ name: 'timeline', params: { namespace, name } }">Back to the operation timeline</RouterLink></p>
                </div>
            </div>
            <ErrorNotice v-else :description="describeError(poller.error.value)" retry-label="Try again" @retry="poller.refresh()" />
        </template>

        <template v-if="operation">
            <FreshnessBar
                :stale="poller.stale.value"
                :fetching="poller.fetching.value"
                :error="poller.error.value"
                :last-success-at="poller.lastSuccessAt.value"
                :next-attempt-at="poller.nextAttemptAt.value"
                :observed-at="service?.observedAt"
                @refresh="poller.refresh()"
            />

            <div class="notice" :class="outcome.tone" :role="outcome.alert ? 'alert' : 'status'" data-testid="outcome">
                <AppIcon :name="outcome.icon" />
                <div class="notice-body">
                    <p>
                        <strong>{{ outcome.title }}</strong> {{ outcome.text }}
                    </p>
                </div>
            </div>

            <RecoveryApprovalPanel
                v-if="operation.mode === 'Emergency'"
                :operation="operation"
                :service="service"
                :approval="approval"
                :namespace="namespace"
                :name="name"
            />

            <section class="card" aria-labelledby="sites-h">
                <div class="card-header"><h2 id="sites-h">Verified and requested</h2></div>
                <div class="card-body">
                    <div class="pair">
                        <div>
                            <h3 class="eyebrow">Verified serving site now</h3>
                            <p>
                                <SiteTag v-if="service?.activeSite" :site="service.activeSite" kind="verified" />
                                <span v-else-if="service" class="tag warning"><AppIcon name="help" />Not verified</span>
                                <span v-else class="muted">Unknown</span>
                            </p>
                        </div>
                        <div>
                            <h3 class="eyebrow">This operation's target</h3>
                            <p><SiteTag :site="operation.target" kind="requested" /></p>
                        </div>
                    </div>
                </div>
            </section>

            <section class="card" aria-labelledby="steps-h">
                <div class="card-header">
                    <div>
                        <h2 id="steps-h">Actions</h2>
                        <p>Results mapped by the controller. Job actions show their pods and containers; open a container's logs to follow its recent output.</p>
                    </div>
                </div>
                <div class="card-body"><ActionSteps :operation="operation" :namespace="namespace" :name="name" /></div>
            </section>

            <section class="card" aria-labelledby="facts-h">
                <div class="card-header"><h2 id="facts-h">Details</h2></div>
                <dl class="card-body facts">
                    <div>
                        <dt>Operation ID</dt>
                        <dd><code>{{ operation.id }}</code></dd>
                    </div>
                    <div>
                        <dt>Service</dt>
                        <dd class="fact-pair">
                            <RouterLink :to="{ name: 'service', params: { namespace, name } }">{{ service?.label ?? name }}</RouterLink>
                            <span class="muted"><code>{{ namespace }}/{{ name }}</code></span>
                        </dd>
                    </div>
                    <div>
                        <dt>Requested</dt>
                        <dd><time :datetime="operation.requestedAt">{{ formatDateTime(operation.requestedAt) }}</time></dd>
                    </div>
                    <div>
                        <dt>Started</dt>
                        <dd><time v-if="operation.startedAt" :datetime="operation.startedAt">{{ formatDateTime(operation.startedAt) }}</time><span v-else class="muted">Not started</span></dd>
                    </div>
                    <div>
                        <dt>Completed</dt>
                        <dd><time v-if="operation.completedAt" :datetime="operation.completedAt">{{ formatDateTime(operation.completedAt) }}</time><span v-else class="muted">Not completed</span></dd>
                    </div>
                    <div>
                        <dt>Duration</dt>
                        <dd>{{ elapsed }}</dd>
                    </div>
                    <div>
                        <dt>Active generation</dt>
                        <dd>{{ generationText(operation) }}</dd>
                    </div>
                    <div v-if="service?.operationId === operation.id">
                        <dt>Slot</dt>
                        <dd>This is the service's current operation.</dd>
                    </div>
                </dl>
            </section>
        </template>
    </div>
</template>

<script lang="ts" setup>
import { showToast } from '@zyno-io/vue-foundation';
import { computed, onBeforeUnmount, watch } from 'vue';

import { transport } from '@/api';
import type { Operation, Service } from '@/api/types';
import { announce } from '@/composables/announce';
import { useRecoveryApproval } from '@/composables/recoveryApproval';
import { usePageTitle } from '@/composables/title';
import { useNow } from '@/composables/useNow';
import { ACTIVE_POLL_MS, IDLE_POLL_MS, usePoller } from '@/composables/usePoller';
import { formatDateTime, formatDuration, shortId } from '@/lib/format';
import { type IconName, modeBadge, operationStateBadge, phaseLabel, siteLabel } from '@/lib/labels';
import { describeError } from '@/lib/messages';
import { awaitingApproval, readRecoveryPoint } from '@/lib/modes';
import { durationMs, generationText } from '@/lib/operations';

import ActionSteps from '@/components/ActionSteps.vue';
import AppIcon from '@/components/AppIcon.vue';
import ErrorNotice from '@/components/ErrorNotice.vue';
import FreshnessBar from '@/components/FreshnessBar.vue';
import LoadingBlock from '@/components/LoadingBlock.vue';
import PageHeader from '@/components/PageHeader.vue';
import RecoveryApprovalPanel from '@/components/RecoveryApprovalPanel.vue';
import SiteTag from '@/components/SiteTag.vue';
import StatusTag from '@/components/StatusTag.vue';

const props = defineProps<{ namespace: string; name: string; operationId: string }>();
const now = useNow();

interface Snapshot {
    operation: Operation;
    service: Service;
}

const poller = usePoller<Snapshot>({
    async fetch(signal) {
        const t = transport();
        const [operation, service] = await Promise.all([
            t.getOperation(props.namespace, props.name, props.operationId, { signal }),
            t.getService(props.namespace, props.name, { signal })
        ]);
        return { operation, service };
    },
    // Two seconds while the operation is moving, ten otherwise (a halted operation can still be resumed by the controller).
    interval: d => (d.operation.state === 'Queued' || d.operation.state === 'Running' ? ACTIVE_POLL_MS : IDLE_POLL_MS),
    onData(d, prev) {
        if (prev && prev.operation.state !== d.operation.state) announce(`Operation is now ${operationStateBadge(d.operation.state).label.toLowerCase()}.`);
    }
});

const operation = computed(() => poller.data.value?.operation ?? null);
const service = computed(() => poller.data.value?.service ?? null);

usePageTitle(() => `Operation ${shortId(props.operationId)}`);

// The approval controller reads the same polled operation; approval is disabled whenever that read is stale.
const approval = useRecoveryApproval(props.namespace, props.name, props.operationId);
watch([operation, poller.stale], ([op, stale]) => approval.sync(op, stale), { immediate: true });
watch(
    () => approval.state.refreshRequests,
    () => poller.refresh()
);
const offApproval = approval.on(e => {
    const message = e === 'accepted' ? 'Approval accepted. KFM has not applied it yet.' : 'Recovery point approved. KFM is rechecking the fence.';
    announce(message);
    showToast({ message, durationSecs: 6 });
});
onBeforeUnmount(offApproval);

const elapsed = computed(() => {
    const op = operation.value;
    const ms = op ? durationMs(op, now.value) : null;
    return ms === null ? '—' : formatDuration(ms);
});

/** What the operator should take from this operation's state. Success is claimed only when the verified site agrees. */
const outcome = computed<{ tone: '' | 'info' | 'success' | 'warning' | 'danger'; icon: IconName; title: string; text: string; alert: boolean }>(() => {
    const op = operation.value;
    const s = service.value;
    if (!op) return { tone: '', icon: 'info', title: '', text: '', alert: false };
    const target = siteLabel(op.target);
    const failed = op.actions.find(a => a.state === 'Failed');
    if (op.mode === 'Emergency' && (op.state === 'Queued' || op.state === 'Running')) {
        const rp = readRecoveryPoint(op);
        if (rp.kind === 'invalid')
            return { tone: 'danger', icon: 'alert-circle', title: 'Recovery point unreadable.', text: `The recorded recovery point could not be read. KFM promotes nothing until a valid point is recorded and approved. The verified site has not changed.`, alert: true };
        if (awaitingApproval(op)) {
            const accepted = approval.state.sent?.status === 'accepted';
            return {
                tone: 'warning',
                icon: 'lock',
                title: accepted ? 'Approval accepted, not yet applied.' : 'Waiting for recovery-point approval.',
                text: accepted
                    ? `KFM has not reported applying the approval yet. It will recheck the fence, then promote the ${target} site. The verified site has not changed.`
                    : `KFM fenced the source and recorded a recovery point. It promotes the ${target} site only after an operator approves that exact point below. The verified site has not changed.`,
                alert: false
            };
        }
        if (op.state === 'Queued')
            return { tone: 'info', icon: 'clock', title: 'Recorded, not started.', text: `The emergency failover to the ${target} site is recorded. KFM fences the source next, then waits for recovery-point approval. The verified site has not changed.`, alert: false };
    }
    switch (op.state) {
        case 'Queued':
            return { tone: 'info', icon: 'clock', title: 'Recorded, not started.', text: `The request to switch to the ${target} site is recorded. A receipt does not confirm writer or traffic activation, and the verified site has not changed.`, alert: false };
        case 'Running':
            return { tone: 'info', icon: 'spinner', title: 'In progress.', text: `Switching to the ${target} site${op.phase ? `, currently ${phaseLabel(op.phase).toLowerCase()}` : ''}. The verified site changes only when KFM has verified the new writer and traffic.`, alert: false };
        case 'Halted':
            return {
                tone: 'danger',
                icon: 'halt',
                title: `Halted${op.phase ? ` at ${phaseLabel(op.phase).toLowerCase()}` : ''}.`,
                text: `${failed ? `${failed.label}: ${failed.summary ?? 'the check did not pass.'} ` : ''}The verified site has not changed. This console cannot resume, retry or cancel it.`,
                alert: true
            };
        case 'Succeeded': {
            const confirmed = !!s && s.activeSite === op.target && (op.activeGenerationAfter === undefined || s.activeGeneration === op.activeGenerationAfter);
            return {
                tone: 'success',
                icon: 'check',
                title: 'Succeeded.',
                text: confirmed
                    ? `The ${target} site is the verified serving site at generation ${s!.activeGeneration}.`
                    : `KFM reports this operation as succeeded. The service's current verified site is shown above.`,
                alert: false
            };
        }
        case 'Failed':
            return { tone: 'danger', icon: 'x', title: 'Failed.', text: `${failed ? `${failed.label}: ${failed.summary ?? 'did not complete.'} ` : ''}The operation ended without switching the verified site.`, alert: true };
        case 'ForceAdvanced':
            return { tone: 'warning', icon: 'forward', title: 'Force advanced.', text: 'This operation was advanced past a halted check outside this console. Review the action results and the verified site.', alert: false };
        default:
            return { tone: '', icon: 'info', title: String(op.state), text: '', alert: false };
    }
});
</script>

<style lang="scss" scoped>
.view {
    display: flex;
    flex-direction: column;
    gap: 16px;
    min-width: 0;
}

.title-id {
    font-size: 0.85em;
}

.empty {
    display: flex;
    flex-direction: column;
    gap: 6px;

    h2 {
        font-size: 14px;
        font-weight: 600;
    }
}

.pair {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 16px;

    p {
        margin-top: 6px;
    }
}

.eyebrow {
    color: var(--text-3);
    font-size: 11.5px;
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
}

@media (max-width: 640px) {
    .pair {
        grid-template-columns: 1fr;
    }
}
</style>
