<template>
    <div>
        <div class="table-wrap hide-narrow">
            <table class="data">
                <caption class="sr-only">Operations, newest first</caption>
                <thead>
                    <tr>
                        <th scope="col">Requested</th>
                        <th scope="col">Operation</th>
                        <th scope="col">Mode</th>
                        <th scope="col">Target</th>
                        <th scope="col">State</th>
                        <th scope="col">Progress</th>
                        <th scope="col" class="num">Generation</th>
                        <th scope="col" class="num">Duration</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="op in operations" :key="op.id" :class="{ current: op.id === currentId }">
                        <td class="nowrap">
                            <time :datetime="op.requestedAt" :title="formatDateTime(op.requestedAt)">{{ formatDateTime(op.requestedAt) }}</time>
                        </td>
                        <th scope="row" class="nowrap">
                            <RouterLink :to="operationPath(namespace, name, op.id)" :aria-label="`Operation ${shortId(op.id)}, ${siteLabel(op.target)} target, ${operationStateBadge(op.state).label}`"
                                ><code>{{ shortId(op.id) }}</code></RouterLink
                            >
                            <span v-if="op.id === currentId" class="tag info current-tag">Current</span>
                        </th>
                        <td><StatusTag :badge="modeBadge(op.mode)" /></td>
                        <td class="nowrap"><AppIcon name="arrow-right" /> {{ siteLabel(op.target) }}</td>
                        <td><StatusTag :badge="operationStateBadge(op.state)" /></td>
                        <td class="nowrap">
                            {{ progressOf(op).done }}/{{ progressOf(op).total }} actions<template v-if="op.phase && (op.state === 'Running' || op.state === 'Halted')">
                                <br /><span class="muted">{{ phaseLabel(op.phase) }}</span></template
                            >
                        </td>
                        <td class="num">{{ generationText(op) }}</td>
                        <td class="num">{{ duration(op) }}</td>
                    </tr>
                </tbody>
            </table>
        </div>

        <ul class="oplist show-narrow">
            <li v-for="op in operations" :key="op.id" class="opcard" :class="{ current: op.id === currentId }">
                <div class="opcard-head">
                    <RouterLink :to="operationPath(namespace, name, op.id)"
                        ><code>{{ shortId(op.id) }}</code></RouterLink
                    >
                    <StatusTag :badge="operationStateBadge(op.state)" />
                </div>
                <dl class="opcard-facts">
                    <div>
                        <dt>Target</dt>
                        <dd>{{ siteLabel(op.target) }}</dd>
                    </div>
                    <div>
                        <dt>Mode</dt>
                        <dd>{{ modeBadge(op.mode).label }}</dd>
                    </div>
                    <div>
                        <dt>Progress</dt>
                        <dd>{{ progressOf(op).done }}/{{ progressOf(op).total }} actions</dd>
                    </div>
                    <div>
                        <dt>Generation</dt>
                        <dd>{{ generationText(op) }}</dd>
                    </div>
                    <div class="wide">
                        <dt>Requested</dt>
                        <dd>
                            <time :datetime="op.requestedAt">{{ formatDateTime(op.requestedAt) }}</time>
                            <template v-if="duration(op) !== '—'"> · {{ duration(op) }}</template>
                        </dd>
                    </div>
                </dl>
            </li>
        </ul>
    </div>
</template>

<script lang="ts" setup>
import type { Operation } from '@/api/types';
import { useNow } from '@/composables/useNow';
import { formatDateTime, formatDuration, shortId } from '@/lib/format';
import { modeBadge, operationStateBadge, phaseLabel, siteLabel } from '@/lib/labels';
import { durationMs, generationText, operationPath, progressOf } from '@/lib/operations';

import AppIcon from './AppIcon.vue';
import StatusTag from './StatusTag.vue';

defineProps<{ operations: readonly Operation[]; namespace: string; name: string; currentId?: string }>();

const now = useNow();
const duration = (op: Operation) => {
    const ms = durationMs(op, now.value);
    return ms === null ? '—' : formatDuration(ms);
};
</script>

<style lang="scss" scoped>
.current-tag {
    margin-left: 6px;
}

tr.current {
    background: var(--info-soft);
}

.oplist {
    display: none;
    margin: 0;
    padding: 0;
    list-style: none;
}

.opcard {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 12px 14px;
    border-bottom: 1px solid var(--border);

    &:last-child {
        border-bottom: 0;
    }

    &.current {
        background: var(--info-soft);
    }
}

.opcard-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
}

.opcard-facts {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 6px 12px;
    margin: 0;
    font-size: 12.5px;

    dt {
        color: var(--text-3);
        font-size: 11.5px;
    }

    dd {
        margin: 0;
    }

    .wide {
        grid-column: 1 / -1;
    }
}

@media (max-width: 720px) {
    .oplist {
        display: block;
    }
}
</style>
