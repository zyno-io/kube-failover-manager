<template>
    <div :id="panelId" class="log-panel" role="region" :aria-label="`Logs: ${container.name} in pod ${pod}`" data-testid="log-panel">
        <div class="log-head">
            <p class="log-status" :class="{ problem: !!errorText }" data-testid="log-status">
                <!-- Only state changes are announced; the read time changes every poll and stays out of the live region. -->
                <span role="status">{{ statusText }}</span><template v-if="readAt"> {{ readAt }}</template>
            </p>
            <button v-if="poller" type="button" class="btn sm ghost" :disabled="poller.fetching.value" @click="poller.refresh()">
                <AppIcon :name="poller.fetching.value ? 'spinner' : 'refresh'" />Refresh
            </button>
        </div>
        <!-- Text interpolation only: log output is never interpreted as HTML. -->
        <pre v-if="text" ref="pre" class="log-text" tabindex="0" :aria-label="`Output of ${container.name}`" data-testid="log-text">{{ text }}</pre>
        <p v-else-if="poller?.data.value" class="muted log-empty">No output yet.</p>
    </div>
</template>

<script lang="ts" setup>
import { computed, effectScope, type EffectScope, nextTick, onScopeDispose, shallowRef, useTemplateRef, watch } from 'vue';

import { transport } from '@/api';
import type { ActionContainer, ActionLogs } from '@/api/types';
import { type Poller, usePoller } from '@/composables/usePoller';
import { formatTime } from '@/lib/format';
import { hasStarted, isSettled, LOG_POLL_MS, logErrorText } from '@/lib/jobs';

import AppIcon from './AppIcon.vue';

const props = defineProps<{
    panelId: string;
    namespace: string;
    name: string;
    operationId: string;
    actionId: string;
    pod: string;
    container: ActionContainer;
}>();

const started = computed(() => hasStarted(props.container));
const settled = computed(() => isSettled(props.container));

// Reading starts only once the container has started, and only while this panel is mounted. Closing the panel,
// the pod disappearing (the parent unmounts the panel) or leaving the page stops the poller and aborts its read.
let scope: EffectScope | null = null;
const poller = shallowRef<Poller<ActionLogs> | null>(null);

function start() {
    if (scope) return;
    scope = effectScope(true);
    poller.value =
        scope.run(() =>
            usePoller<ActionLogs>({
                fetch: signal =>
                    transport().readActionLogs(props.namespace, props.name, props.operationId, props.actionId, { pod: props.pod, container: props.container.name }, { signal }),
                // A terminated container's output is final: one read after it settles, then stop.
                interval: () => (settled.value ? null : LOG_POLL_MS)
            })
        ) ?? null;
}

// One watcher, so a container that goes from waiting straight to terminated gets a single read. Once the poller
// exists, a container that finishes gets one more read so its final lines are not missed (unless the server
// already reported the pod gone).
watch(
    [started, settled],
    ([hasOutput, finished], previous) => {
        if (!hasOutput) return;
        if (!scope) return start();
        const p = poller.value;
        if (finished && previous && !previous[1] && p && !p.gone.value) void p.refresh();
    },
    { immediate: true }
);

onScopeDispose(() => {
    scope?.stop();
    scope = null;
    poller.value = null;
});

const text = computed(() => poller.value?.data.value?.text ?? '');
const errorText = computed(() => {
    const err = poller.value?.error.value;
    return err ? logErrorText(err) : '';
});

const statusText = computed(() => {
    const c = props.container;
    if (!started.value) return `No output yet. The container has not started (${c.reason || c.state}).`;
    const p = poller.value;
    if (!p) return '';
    if (p.gone.value) return logErrorText(p.error.value!);
    if (errorText.value) return p.data.value ? `${errorText.value} Showing the last successful read.` : errorText.value;
    if (!p.data.value) return 'Reading logs…';
    if (settled.value) return 'The container finished. This is its final output.';
    return 'Following recent output while this panel is open.';
});

const readAt = computed(() => {
    const at = poller.value?.lastSuccessAt.value;
    return at === null || at === undefined ? '' : `Read at ${formatTime(new Date(at).toISOString())}.`;
});

// Keep the view pinned to the newest line unless the operator scrolled up to read something.
const pre = useTemplateRef<HTMLPreElement>('pre');
let pinned = true;
watch(
    text,
    async () => {
        const el = pre.value;
        if (el) pinned = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
        await nextTick();
        if (pinned && pre.value) pre.value.scrollTop = pre.value.scrollHeight;
    },
    { flush: 'pre' }
);
</script>

<style lang="scss" scoped>
.log-panel {
    display: flex;
    flex-direction: column;
    gap: 6px;
    margin-top: 8px;
    padding: 8px 10px;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--surface-2);
}

.log-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
}

.log-status {
    color: var(--text-3);
    font-size: 12px;

    &.problem {
        color: var(--warning);
    }
}

.log-text {
    max-height: 320px;
    margin: 0;
    padding: 8px 10px;
    overflow: auto;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--surface);
    color: var(--text);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 1.5;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
}

.log-empty {
    font-size: 12px;
}
</style>
