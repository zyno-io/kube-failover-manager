<template>
    <div class="steps">
        <div class="progress-line">
            <progress class="bar" :value="done" :max="Math.max(total, 1)" :aria-label="`${done} of ${total} actions complete`" />
            <p class="muted" data-testid="progress-text">{{ done }} of {{ total }} actions complete</p>
        </div>

        <p v-if="!total" class="muted">No action results have been recorded yet.</p>

        <ol v-else class="phases">
            <li v-for="g in groups" :key="g.phase" class="phase" :class="{ current: operation.state === 'Running' && operation.phase === g.phase }">
                <h4>{{ phaseLabel(g.phase) }}</h4>
                <ol class="actions">
                    <li v-for="(a, i) in g.actions" :key="a.id ?? i" class="action" :class="a.state.toLowerCase()" :aria-current="a.state === 'Running' ? 'step' : undefined">
                        <StatusTag :badge="actionStateBadge(a.state)" />
                        <div class="action-main">
                            <p class="action-label">{{ a.label }}</p>
                            <p v-if="a.summary" class="action-summary" :class="{ failed: a.state === 'Failed' }">{{ a.summary }}</p>
                            <p v-if="a.startedAt || a.completedAt" class="action-times muted">
                                <template v-if="a.startedAt">Started <time :datetime="a.startedAt">{{ formatTime(a.startedAt) }}</time></template>
                                <template v-if="a.completedAt"> · finished <time :datetime="a.completedAt">{{ formatTime(a.completedAt) }}</time></template>
                            </p>
                            <ActionJobStatus v-if="actionJob(a)" :job="actionJob(a)!" :action="a" :operation-id="operation.id" :namespace="namespace" :name="name" />
                        </div>
                    </li>
                </ol>
            </li>
        </ol>
    </div>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import type { Action, Operation, Phase } from '@/api/types';
import { actionStateBadge, PHASE_ORDER, phaseLabel } from '@/lib/labels';
import { formatTime } from '@/lib/format';
import { actionJob } from '@/lib/jobs';
import { progressOf } from '@/lib/operations';

import ActionJobStatus from './ActionJobStatus.vue';
import StatusTag from './StatusTag.vue';

// namespace and name address live log reads; without them Job actions still show their Kubernetes state.
const props = defineProps<{ operation: Operation; namespace?: string; name?: string }>();

const progress = computed(() => progressOf(props.operation));
const done = computed(() => progress.value.done);
const total = computed(() => progress.value.total);

// Group by phase in controller order; unknown future phases are kept rather than dropped.
const groups = computed(() => {
    const byPhase = new Map<Phase, Action[]>();
    for (const a of props.operation.actions) byPhase.set(a.phase, [...(byPhase.get(a.phase) ?? []), a]);
    const known = PHASE_ORDER.filter(p => byPhase.has(p));
    const extra = [...byPhase.keys()].filter(p => !PHASE_ORDER.includes(p));
    return [...known, ...extra].map(phase => ({ phase, actions: byPhase.get(phase)! }));
});
</script>

<style lang="scss" scoped>
.steps {
    display: flex;
    flex-direction: column;
    gap: 14px;
}

.progress-line {
    display: flex;
    align-items: center;
    gap: 12px;
    font-size: 12.5px;
}

.bar {
    flex: 1;
    height: 6px;
    min-width: 80px;
    appearance: none;
    border: 0;
    border-radius: 3px;
    overflow: hidden;
    background: var(--surface-3);
    accent-color: var(--accent);

    &::-webkit-progress-bar {
        background: var(--surface-3);
    }

    &::-webkit-progress-value {
        background: var(--accent);
    }

    &::-moz-progress-bar {
        background: var(--accent);
    }
}

.phases,
.actions {
    margin: 0;
    padding: 0;
    list-style: none;
}

.phases {
    display: flex;
    flex-direction: column;
    gap: 14px;
}

.phase h4 {
    margin-bottom: 6px;
    color: var(--text-3);
    font-size: 11.5px;
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
}

.phase.current h4 {
    color: var(--info);
}

.actions {
    border: 1px solid var(--border);
    border-radius: var(--radius);
}

.action {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 10px 12px;
    border-bottom: 1px solid var(--border);

    &:last-child {
        border-bottom: 0;
    }

    &.running {
        background: var(--info-soft);
    }

    &.failed {
        background: var(--danger-soft);
    }

    // Keep tags a fixed width so labels line up down the list.
    :deep(.tag) {
        min-width: 86px;
        justify-content: flex-start;
    }
}

.action-main {
    flex: 1;
    min-width: 0;
}

.action-label {
    font-size: 13px;
    font-weight: 500;
    overflow-wrap: anywhere;
}

.action-summary {
    margin-top: 2px;
    color: var(--text-2);
    font-size: 12.5px;

    &.failed {
        color: var(--danger);
    }
}

.action-times {
    margin-top: 2px;
    font-size: 11.5px;
}

@media (max-width: 520px) {
    .action {
        flex-direction: column;
        gap: 6px;
    }
}
</style>
