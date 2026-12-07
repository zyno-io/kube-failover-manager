<template>
    <div class="flow">
        <section class="panel" aria-labelledby="verified-h">
            <h3 id="verified-h" class="eyebrow">Verified serving site</h3>
            <div>
                <p class="value">
                    <SiteTag v-if="service.activeSite" :site="service.activeSite" kind="verified" />
                    <span v-else class="tag warning"><AppIcon name="help" />Not verified</span>
                </p>
                <p v-if="service.activeSite" class="site-generation">Generation {{ service.activeGeneration }}</p>
            </div>
            <p class="detail muted">
                <template v-if="service.activeSite">Changes only after KFM verifies the writer and traffic.</template>
                <template v-else>No serving site has been confirmed yet.</template>
            </p>
        </section>

        <div class="between" aria-hidden="true"><AppIcon name="arrow-right" /></div>

        <section class="panel" :class="{ idle: !requested }" aria-labelledby="requested-h">
            <h3 id="requested-h" class="eyebrow">Requested target</h3>
            <template v-if="requested">
                <p class="value">
                    <SiteTag :site="requested" kind="requested" />
                    <StatusTag :badge="operationStateBadge(operationState)" />
                </p>
                <p class="detail muted">{{ requestedDetail }}</p>
            </template>
            <template v-else>
                <p class="value muted">None</p>
                <p class="detail muted">No transition is requested for this service.</p>
            </template>
        </section>
    </div>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import type { Operation, OperationState, Service, Site } from '@/api/types';
import { operationStateBadge, phaseLabel } from '@/lib/labels';
import { awaitingApproval } from '@/lib/modes';

import AppIcon from './AppIcon.vue';
import SiteTag from './SiteTag.vue';
import StatusTag from './StatusTag.vue';

const props = defineProps<{ service: Service; operation?: Operation | null }>();

const active = computed(() => props.service.state === 'Queued' || props.service.state === 'Running' || props.service.state === 'Halted');

// The requested site is its own fact: it can differ from the verified site for the whole transition.
const requested = computed<Site | null>(() => (active.value ? (props.service.requestedSite ?? props.operation?.target ?? null) : null));
const operationState = computed<OperationState>(() => (props.service.state === 'Halted' ? 'Halted' : props.service.state === 'Running' ? 'Running' : 'Queued'));

const requestedDetail = computed(() => {
    const phase = props.operation?.phase ? ` at ${phaseLabel(props.operation.phase).toLowerCase()}` : '';
    switch (props.service.state) {
        case 'Queued':
            return 'Recorded. The controller has not started it. A receipt is not confirmation.';
        case 'Running':
            if (awaitingApproval(props.operation)) return 'Emergency failover waiting for recovery-point approval. The source is fenced and nothing is promoted until an operator approves.';
            return `In progress${phase}. DNS can move before the new writer and admission gates are verified, so the verified site stays unchanged until then.`;
        case 'Halted':
            return `Halted${phase}. The verified site is unchanged. This console cannot resume or cancel it.`;
        default:
            return '';
    }
});
</script>

<style lang="scss" scoped>
.flow {
    display: grid;
    grid-template-columns: 1fr auto 1fr;
    align-items: stretch;
    gap: 12px;
}

.panel {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
    padding: 14px 16px;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface-2);

    &.idle {
        background: transparent;
        border-style: dashed;
    }
}

.eyebrow {
    color: var(--text-3);
    font-size: 11.5px;
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
}

.value {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    font-size: 15px;
    font-weight: 600;
}

.detail {
    font-size: 12.5px;
}

.between {
    display: grid;
    place-items: center;
    color: var(--text-3);
}

@media (max-width: 640px) {
    .flow {
        grid-template-columns: 1fr;
    }

    .between {
        transform: rotate(90deg);
        height: 16px;
    }
}
</style>
