<template>
    <div class="view">
        <PageHeader>
            <template #crumbs>
                <li><RouterLink :to="{ name: 'inventory' }">Services</RouterLink></li>
                <li>
                    <RouterLink :to="{ name: 'service', params: { namespace, name } }">{{ service?.label ?? `${namespace}/${name}` }}</RouterLink>
                </li>
                <li aria-current="page">Operations</li>
            </template>
            <template #title>Operation timeline</template>
            <template #meta>
                <code class="muted">{{ namespace }}/{{ name }}</code>
                <StatusTag v-if="service" :badge="serviceStateBadge(service.state)" />
            </template>
        </PageHeader>

        <LoadingBlock v-if="!data && !poller.error.value" label="Loading operations" />

        <template v-else-if="!data && poller.error.value">
            <div v-if="poller.gone.value" class="card">
                <div class="card-body empty">
                    <h2>Service not found</h2>
                    <p class="muted">There is no service <code>{{ namespace }}/{{ name }}</code> in your authorized inventory.</p>
                    <p><RouterLink :to="{ name: 'inventory' }">Back to all services</RouterLink></p>
                </div>
            </div>
            <ErrorNotice v-else :description="describeError(poller.error.value)" retry-label="Try again" @retry="poller.refresh()" />
        </template>

        <template v-if="data">
            <FreshnessBar
                :stale="poller.stale.value"
                :fetching="poller.fetching.value"
                :error="poller.error.value"
                :last-success-at="poller.lastSuccessAt.value"
                :next-attempt-at="poller.nextAttemptAt.value"
                :observed-at="service?.observedAt"
                @refresh="poller.refresh()"
            />

            <section class="card" aria-labelledby="timeline-h">
                <div class="card-header">
                    <div>
                        <h2 id="timeline-h">Operations</h2>
                        <p>Newest first, including a request queued for this service. Planned, legacy and emergency requests all appear here.</p>
                    </div>
                </div>

                <div v-if="!operations.length" class="card-body empty">
                    <h2>No operations yet</h2>
                    <p class="muted">Nothing has been requested for this service. Planned switchovers are started from the <RouterLink :to="{ name: 'service', params: { namespace, name } }">service page</RouterLink>.</p>
                </div>
                <OperationList v-else :operations="operations" :namespace="namespace" :name="name" :current-id="service?.operationId" />

                <div v-if="moreError" class="card-body">
                    <ErrorNotice :description="moreError" retry-label="Try again" @retry="loadOlder" />
                </div>

                <div v-if="operations.length" class="card-body pager">
                    <p class="muted" role="status">{{ operations.length }} loaded · {{ nextCursor ? 'more available' : 'end of history' }}</p>
                    <button v-if="nextCursor" type="button" class="btn sm" :disabled="loadingMore" :aria-busy="loadingMore" @click="loadOlder">
                        <AppIcon v-if="loadingMore" name="spinner" />{{ loadingMore ? 'Loading…' : 'Load older operations' }}
                    </button>
                </div>
            </section>
        </template>
    </div>
</template>

<script lang="ts" setup>
import { computed, ref } from 'vue';

import { transport } from '@/api';
import type { Operation, OperationPage, Service } from '@/api/types';
import { announce } from '@/composables/announce';
import { usePageTitle } from '@/composables/title';
import { ACTIVE_POLL_MS, IDLE_POLL_MS, usePoller } from '@/composables/usePoller';
import { isInTransition, serviceStateBadge } from '@/lib/labels';
import { describeError, type ErrorDescription } from '@/lib/messages';
import { mergeOperations } from '@/lib/operations';
import { ApiError } from '@/api/errors';

import AppIcon from '@/components/AppIcon.vue';
import ErrorNotice from '@/components/ErrorNotice.vue';
import FreshnessBar from '@/components/FreshnessBar.vue';
import LoadingBlock from '@/components/LoadingBlock.vue';
import OperationList from '@/components/OperationList.vue';
import PageHeader from '@/components/PageHeader.vue';
import StatusTag from '@/components/StatusTag.vue';

const props = defineProps<{ namespace: string; name: string }>();

const PAGE_SIZE = 25;

interface Snapshot {
    service: Service;
    page: OperationPage;
}

// The poller refreshes the newest page; older pages the operator has loaded are kept separately and
// merged by ID, so a refresh never throws away history that was paged in.
const poller = usePoller<Snapshot>({
    async fetch(signal) {
        const t = transport();
        const [service, page] = await Promise.all([
            t.getService(props.namespace, props.name, { signal }),
            t.listOperations(props.namespace, props.name, { limit: PAGE_SIZE }, { signal })
        ]);
        return { service, page };
    },
    interval: d => (isInTransition(d.service.state) ? ACTIVE_POLL_MS : IDLE_POLL_MS)
});

const data = computed(() => poller.data.value);
const service = computed(() => data.value?.service ?? null);

const older = ref<Operation[]>([]);
const olderCursor = ref<string | undefined>(undefined);
const olderLoaded = ref(false);
const loadingMore = ref(false);
const moreError = ref<ErrorDescription | null>(null);

const operations = computed(() => mergeOperations(data.value?.page.operations ?? [], older.value));
// Until an older page is loaded the next cursor comes from the live first page; afterwards from the last older page.
const nextCursor = computed(() => (olderLoaded.value ? olderCursor.value : data.value?.page.nextCursor));

usePageTitle(() => `Operations · ${service.value?.label ?? `${props.namespace}/${props.name}`}`);

async function loadOlder() {
    const cursor = nextCursor.value;
    if (!cursor || loadingMore.value) return;
    loadingMore.value = true;
    moreError.value = null;
    try {
        const page = await transport().listOperations(props.namespace, props.name, { cursor, limit: PAGE_SIZE });
        older.value = mergeOperations(older.value, page.operations);
        olderCursor.value = page.nextCursor;
        olderLoaded.value = true;
        announce(`${page.operations.length} older operations loaded.`);
    } catch (e) {
        if (e instanceof ApiError && e.status === 401) await poller.refresh();
        else moreError.value = describeError(e instanceof ApiError ? e : new ApiError('malformed', 'Unexpected failure.'));
    } finally {
        loadingMore.value = false;
    }
}
</script>

<style lang="scss" scoped>
.view {
    display: flex;
    flex-direction: column;
    gap: 16px;
    min-width: 0;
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

.pager {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    border-top: 1px solid var(--border);
    font-size: 12.5px;
}
</style>
