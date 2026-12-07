<template>
    <div class="job" data-testid="action-job">
        <div class="job-head">
            <p class="job-name"><span class="muted">Job</span> <code>{{ job.name }}</code></p>
            <a v-if="grafanaUrl" class="job-link" :href="grafanaUrl" target="_blank" rel="noopener noreferrer" data-testid="grafana-link">
                Historical logs in Grafana<span class="sr-only"> (opens in a new tab)</span>
            </a>
        </div>

        <p v-if="!pods.length" class="muted job-empty" data-testid="no-pods">{{ emptyText }}</p>
        <ul v-else class="pods">
            <li v-for="(p, pi) in pods" :key="p.name" class="pod" data-testid="action-pod">
                <p class="pod-head">
                    <span class="muted">Pod</span> <code class="pod-name">{{ p.name }}</code>
                    <span class="muted"> · {{ p.phase }}<template v-if="p.reason"> ({{ p.reason }})</template></span>
                </p>
                <ul class="containers">
                    <li v-for="(c, ci) in p.containers" :key="c.name" class="container" data-testid="action-container">
                        <div class="container-row">
                            <StatusTag :badge="containerBadge(c)" />
                            <div class="container-main">
                                <p class="container-name">
                                    {{ c.name }}
                                    <code v-if="c.image" class="image" title="Container image">{{ c.image }}</code>
                                </p>
                                <p v-if="containerFacts(c)" class="container-facts muted">{{ containerFacts(c) }}</p>
                                <p v-if="containerHint(c)" class="container-hint" :class="containerHint(c)!.tone">{{ containerHint(c)!.text }}</p>
                            </div>
                            <button
                                v-if="logsAvailable"
                                type="button"
                                class="btn sm"
                                :aria-expanded="isOpen(p.name, c.name)"
                                :aria-controls="isOpen(p.name, c.name) ? panelId(pi, ci) : undefined"
                                data-testid="log-toggle"
                                @click="toggle(p.name, c.name)"
                            >
                                <AppIcon :name="isOpen(p.name, c.name) ? 'chevron-down' : 'chevron-right'" />
                                {{ isOpen(p.name, c.name) ? 'Hide logs' : 'Show logs' }}
                                <span class="sr-only">for {{ c.name }}</span>
                            </button>
                        </div>
                        <ActionLogPanel
                            v-if="logsAvailable && isOpen(p.name, c.name)"
                            :panel-id="panelId(pi, ci)"
                            :namespace="namespace!"
                            :name="name!"
                            :operation-id="operationId"
                            :action-id="action.id!"
                            :pod="p.name"
                            :container="c"
                        />
                    </li>
                </ul>
            </li>
        </ul>

        <p v-if="pods.length && !isOperator" class="muted job-note" data-testid="logs-operator-only">Container logs are available to Operators only.</p>
        <p v-if="removedNote" class="muted job-note" data-testid="logs-stopped">{{ removedNote }}</p>
    </div>
</template>

<script lang="ts" setup>
import { computed, ref, useId, watch } from 'vue';

import type { Action, ActionJob } from '@/api/types';
import { announce } from '@/composables/announce';
import { auth } from '@/composables/auth';
import { containerBadge, containerFacts, containerHint, jobPods, safeHttpUrl } from '@/lib/jobs';

import ActionLogPanel from './ActionLogPanel.vue';
import AppIcon from './AppIcon.vue';
import StatusTag from './StatusTag.vue';

const props = defineProps<{
    job: ActionJob;
    action: Action;
    operationId: string;
    /** Live logs need the service address and the action ID; without them only the Kubernetes state is shown. */
    namespace?: string;
    name?: string;
}>();

const uid = useId();
const panelId = (pi: number, ci: number) => `${uid}-logs-${pi}-${ci}`;

const pods = computed(() => jobPods(props.job));
const grafanaUrl = computed(() => safeHttpUrl(props.job.grafanaLogsUrl));
// The server serves container logs to Operators only; a viewer sees the Kubernetes state without a control that would be refused.
const isOperator = computed(() => auth.session?.user.role === 'Operator');
const logsAvailable = computed(() => isOperator.value && !!props.namespace && !!props.name && !!props.action.id);

const emptyText = computed(() => {
    if (props.action.state === 'Pending' || props.action.state === 'Running') return 'No pod has been created for this Job yet.';
    return grafanaUrl.value ? 'This Job has no pods now. Check Grafana for retained output.' : 'This Job has no pods now.';
});

// Open panels, keyed by pod and container. Each panel polls only while it is open.
const open = ref<string[]>([]);
const key = (pod: string, container: string) => JSON.stringify([pod, container]);
const isOpen = (pod: string, container: string) => open.value.includes(key(pod, container));
function toggle(pod: string, container: string) {
    const k = key(pod, container);
    open.value = open.value.includes(k) ? open.value.filter(x => x !== k) : [...open.value, k];
    removedNote.value = '';
}

// A pod or container that disappears closes its panel, which stops its reads.
const removedNote = ref('');
watch(pods, now => {
    const present = new Set(now.flatMap(p => p.containers.map(c => key(p.name, c.name))));
    const gone = open.value.filter(k => !present.has(k));
    if (!gone.length) return;
    open.value = open.value.filter(k => present.has(k));
    const [pod] = JSON.parse(gone[0]!) as [string, string];
    removedNote.value = `Pod ${pod} was removed, so its live logs stopped.${grafanaUrl.value ? ' Check Grafana for retained output.' : ''}`;
    announce(removedNote.value);
});
</script>

<style lang="scss" scoped>
.job {
    display: flex;
    flex-direction: column;
    gap: 6px;
    margin-top: 8px;
    padding-top: 8px;
    border-top: 1px dashed var(--border);
    font-size: 12.5px;
}

.job-head {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    justify-content: space-between;
    gap: 4px 12px;
}

.job-name,
.pod-head {
    overflow-wrap: anywhere;
}

.job-link {
    font-size: 12px;
}

.pods,
.containers {
    margin: 0;
    padding: 0;
    list-style: none;
}

.pods {
    display: flex;
    flex-direction: column;
    gap: 8px;
}

.containers {
    display: flex;
    flex-direction: column;
    gap: 6px;
    margin-top: 4px;
}

.container-row {
    display: flex;
    align-items: flex-start;
    gap: 10px;

    // Keep tags a fixed width so container names line up.
    :deep(.tag) {
        min-width: 86px;
        justify-content: flex-start;
    }

    .btn {
        margin-left: auto;
    }
}

.container-main {
    flex: 1;
    min-width: 0;
}

.container-name {
    font-weight: 500;
    overflow-wrap: anywhere;
}

.image {
    margin-left: 4px;
    color: var(--text-2);
    font-weight: 400;
}

.container-facts {
    font-size: 11.5px;
}

.container-hint {
    margin-top: 2px;
    color: var(--text-2);

    &.danger {
        color: var(--danger);
    }

    &.warning {
        color: var(--warning);
    }
}

.job-empty,
.job-note {
    font-size: 12px;
}

@media (max-width: 520px) {
    .container-row {
        flex-wrap: wrap;
    }
}
</style>
