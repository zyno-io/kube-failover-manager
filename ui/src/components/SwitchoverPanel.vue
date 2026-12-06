<template>
    <section class="card" aria-labelledby="switchover-h" :aria-busy="state.step === 'submitting'">
        <div class="card-header">
            <div>
                <h2 id="switchover-h">{{ emergency ? 'Switchover and emergency failover' : 'Planned switchover' }}</h2>
                <p v-if="!emergency">Move this service to the other site in KFM's controlled sequence. KFM runs every step and verifies the result.</p>
                <p v-else>
                    A planned switchover runs KFM's controlled sequence. An emergency failover fences the source and waits for an operator to approve the recorded recovery point
                    before it promotes. You choose the mode when you review.
                </p>
            </div>
        </div>
        <div class="card-body stack">
            <div v-if="state.intent && state.step !== 'submitting'" class="notice warning" role="status" data-testid="unresolved">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p>
                        <strong>An earlier request may have been recorded.</strong>
                        {{ state.intent.mode === 'Emergency' ? 'An emergency failover' : 'A switch' }} to the {{ siteLabel(state.intent.target) }} site was sent but never confirmed. Request <code>{{ shortId(state.intent.requestId) }}</code> was not sent again.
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

            <p v-if="!targets.length" class="muted">No {{ emergency ? '' : 'planned ' }}switchover is offered for this service.</p>

            <ul v-else class="targets">
                <li v-for="t in targets" :key="t" class="target">
                    <div class="target-main">
                        <p class="target-title">Switch to the {{ siteLabel(t) }} site</p>
                        <p class="muted target-sub">
                            {{ directionLabel(t) }}:
                            {{ t === 'Failover' ? 'the standby-side site becomes the serving site.' : 'return service to the primary-side site.' }}
                        </p>
                        <!-- Profiles with emergency targets show what the server reports for each mode. Planned-only profiles keep the simple row. -->
                        <ul v-if="emergency" class="modes" :data-testid="`modes-${t}`">
                            <li v-for="m in modesFor(service, t)" :key="m.mode">
                                <StatusTag :badge="modeAvailability(m)" />
                                <span v-if="!m.capability.allowed" class="muted"> {{ reasonText(m.capability.reason) }}</span>
                            </li>
                        </ul>
                    </div>
                    <div class="target-action">
                        <button
                            type="button"
                            class="btn primary"
                            :disabled="blockedFor(t) !== null"
                            :aria-describedby="`why-${t}`"
                            @click="sw.open(service, t)"
                        >
                            <AppIcon name="switch" />Review {{ directionLabel(t).toLowerCase() }}…
                        </button>
                        <p v-if="blockedFor(t)" :id="`why-${t}`" class="why">{{ blockedFor(t) }}</p>
                    </div>
                </li>
            </ul>
        </div>

        <SwitchoverDialog :switchover="sw" />
    </section>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import type { Service, Site } from '@/api/types';
import { useSessionInfo } from '@/composables/session';
import type { Switchover } from '@/composables/switchover';
import { shortId } from '@/lib/format';
import { type Badge, directionLabel, reasonText, siteLabel } from '@/lib/labels';
import { eligibleModes, type ModeCapability, modesFor, offersEmergency, reportedTargets } from '@/lib/modes';

import AppIcon from './AppIcon.vue';
import StatusTag from './StatusTag.vue';
import SwitchoverDialog from './SwitchoverDialog.vue';

const props = defineProps<{ service: Service; stale: boolean; switchover: Switchover }>();

const sw = props.switchover;
const state = sw.state;
const { isOperator } = useSessionInfo();

const emergency = computed(() => offersEmergency(props.service));
const targets = computed(() => reportedTargets(props.service));

const modeAvailability = (m: ModeCapability): Badge =>
    m.capability.allowed
        ? { label: `${m.mode} available`, tone: m.mode === 'Emergency' ? 'danger' : 'success', icon: m.mode === 'Emergency' ? 'alert-triangle' : 'check' }
        : { label: `${m.mode} unavailable`, tone: 'neutral', icon: 'minus' };

/** Why this target cannot be reviewed right now; null when it can. Always shown as visible text. */
function blockedFor(target: Site): string | null {
    if (state.step === 'submitting') return 'A request is being submitted.';
    if (state.intent) return 'An earlier request is awaiting confirmation. See the notice above.';
    if (!isOperator.value) return 'Read-only: your account cannot submit switchovers.';
    if (props.stale) return 'Data is stale. Waiting for a fresh read.';
    if (!eligibleModes(props.service, target).length) {
        const first = modesFor(props.service, target)[0];
        return reasonText(first?.capability.reason);
    }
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

.modes {
    display: flex;
    flex-direction: column;
    gap: 4px;
    margin: 6px 0 0;
    padding: 0;
    list-style: none;
    font-size: 12px;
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
