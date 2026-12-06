<template>
    <section class="card" aria-labelledby="switchover-h" :aria-busy="state.step === 'submitting'">
        <div class="card-header">
            <div>
                <h2 id="switchover-h">Planned switchover</h2>
                <p>Move this service to the other site in KFM's controlled sequence. KFM runs every step and verifies the result.</p>
            </div>
        </div>
        <div class="card-body stack">
            <div v-if="state.intent && state.step !== 'submitting'" class="notice warning" role="status" data-testid="unresolved">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p>
                        <strong>An earlier request may have been recorded.</strong>
                        A switch to the {{ siteLabel(state.intent.target) }} site was sent but never confirmed. Request <code>{{ shortId(state.intent.requestId) }}</code> was not sent again.
                        <template v-if="state.lookup === 'not-found'">It is not recorded yet.</template>
                        <template v-else-if="state.lookup === 'failed'">Looking it up failed.</template>
                    </p>
                </div>
                <div class="notice-actions">
                    <button type="button" class="btn sm" :disabled="state.lookup === 'checking'" @click="lookUp">{{ state.lookup === 'checking' ? 'Checking…' : 'Check outcome' }}</button>
                    <button type="button" class="btn sm ghost" @click="sw.open(service, state.intent.target)">Details</button>
                </div>
            </div>

            <div v-if="!isOperator" class="notice info" data-testid="read-only">
                <AppIcon name="eye" />
                <div class="notice-body">
                    <p><strong>Read-only.</strong> Your account can view this service but cannot submit switchovers.</p>
                </div>
            </div>

            <p v-if="!service.plannedTargets.length" class="muted">No planned switchover is offered for this service.</p>

            <ul v-else class="targets">
                <li v-for="c in service.plannedTargets" :key="c.target" class="target">
                    <div class="target-main">
                        <p class="target-title">Switch to the {{ siteLabel(c.target) }} site</p>
                        <p class="muted target-sub">
                            {{ directionLabel(c.target) }}:
                            {{ c.target === 'Failover' ? 'the standby-side site becomes the serving site.' : 'return service to the primary-side site.' }}
                        </p>
                    </div>
                    <div class="target-action">
                        <button
                            type="button"
                            class="btn primary"
                            :disabled="blockedFor(c) !== null"
                            :aria-describedby="`why-${c.target}`"
                            @click="sw.open(service, c.target)"
                        >
                            <AppIcon name="switch" />Review {{ directionLabel(c.target).toLowerCase() }}…
                        </button>
                        <p v-if="blockedFor(c)" :id="`why-${c.target}`" class="why">{{ blockedFor(c) }}</p>
                    </div>
                </li>
            </ul>
        </div>

        <SwitchoverDialog :switchover="sw" />
    </section>
</template>

<script lang="ts" setup>
import type { Capability, Service } from '@/api/types';
import { useSessionInfo } from '@/composables/session';
import type { Switchover } from '@/composables/switchover';
import { shortId } from '@/lib/format';
import { directionLabel, reasonText, siteLabel } from '@/lib/labels';

import AppIcon from './AppIcon.vue';
import SwitchoverDialog from './SwitchoverDialog.vue';

const props = defineProps<{ service: Service; stale: boolean; switchover: Switchover }>();

const sw = props.switchover;
const state = sw.state;
const { isOperator } = useSessionInfo();

/** Why this target cannot be reviewed right now; null when it can. Always shown as visible text. */
function blockedFor(c: Capability): string | null {
    if (state.step === 'submitting') return 'A request is being submitted.';
    if (state.intent) return 'An earlier request is awaiting confirmation. See the notice above.';
    if (!isOperator.value) return 'Read-only: your account cannot submit switchovers.';
    if (props.stale) return 'Data is stale. Waiting for a fresh read.';
    if (!c.allowed) return reasonText(c.reason);
    if (props.service.state !== 'Idle') return 'An operation is already pending or running.';
    return null;
}

const lookUp = () => void sw.check();
</script>

<style lang="scss" scoped>
.stack {
    display: flex;
    flex-direction: column;
    gap: 12px;
}

.targets {
    display: flex;
    flex-direction: column;
    margin: 0;
    padding: 0;
    list-style: none;
    border: 1px solid var(--border);
    border-radius: var(--radius);
}

.target {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    padding: 12px 14px;
    border-bottom: 1px solid var(--border);

    &:last-child {
        border-bottom: 0;
    }
}

.target-title {
    font-weight: 600;
}

.target-sub {
    font-size: 12.5px;
}

.target-action {
    display: flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 6px;
    max-width: 300px;
}

.why {
    color: var(--text-2);
    font-size: 12.5px;
    text-align: right;
}

@media (max-width: 640px) {
    .target {
        flex-direction: column;
        align-items: stretch;
        gap: 10px;
    }

    .target-action {
        align-items: stretch;
        max-width: none;

        .btn {
            width: 100%;
            height: 40px;
        }
    }

    .why {
        text-align: left;
    }
}
</style>
