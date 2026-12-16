<template>
    <div class="view">
        <PageHeader>
            <template #crumbs>
                <li><RouterLink :to="{ name: 'inventory' }">Services</RouterLink></li>
                <li aria-current="page">{{ service?.label ?? `${namespace}/${name}` }}</li>
            </template>
            <template #title>{{ service?.label ?? name }}</template>
            <template #meta>
                <StatusTag v-if="service" :badge="serviceStateBadge(service.state)" />
                <code class="muted">{{ namespace }}/{{ name }}</code>
                <span v-if="service" class="tag">{{ publicationLabel(service.publication) }}</span>
            </template>
        </PageHeader>

        <LoadingBlock v-if="!service && !poller.error.value" label="Loading service" />

        <template v-else-if="!service && poller.error.value">
            <div v-if="poller.gone.value" class="card">
                <div class="card-body empty">
                    <h2>Service not found</h2>
                    <p class="muted">There is no service <code>{{ namespace }}/{{ name }}</code> in your authorized inventory.</p>
                    <p><RouterLink :to="{ name: 'inventory' }">Back to all services</RouterLink></p>
                </div>
            </div>
            <ErrorNotice v-else :description="describeError(poller.error.value)" retry-label="Try again" @retry="poller.refresh()" />
        </template>

        <template v-if="service">
            <FreshnessBar
                :stale="poller.stale.value"
                :fetching="poller.fetching.value"
                :error="poller.error.value"
                :last-success-at="poller.lastSuccessAt.value"
                :next-attempt-at="poller.nextAttemptAt.value"
                :observed-at="service.observedAt"
                @refresh="poller.refresh()"
            >
                <template #actions>
                    <button ref="switchoverTrigger" type="button" class="btn sm" aria-haspopup="dialog" data-testid="switchover-open" @click="chooserOpen = true">
                        <AppIcon name="switch" />Switchover…
                    </button>
                    <button v-if="isOperator" ref="yamlTrigger" type="button" class="btn sm" aria-haspopup="dialog" data-testid="yaml-open" @click="yamlOpen = true">
                        <AppIcon name="code" />View YAML
                    </button>
                </template>
            </FreshnessBar>

            <!-- An unconfirmed request stays visible on the page, not only inside the switchover dialog. -->
            <div v-if="sw.state.intent && sw.state.step !== 'submitting'" class="notice warning" role="status" data-testid="unresolved">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p>
                        <strong>An earlier request may have been recorded.</strong>
                        {{ sw.state.intent.mode === 'Emergency' ? 'An emergency failover' : 'A switch' }} to the {{ siteLabel(sw.state.intent.target) }} site was sent but
                        never confirmed. Request <code>{{ shortId(sw.state.intent.requestId) }}</code> was not sent again.
                        <template v-if="sw.state.lookup === 'not-found'">It is not recorded yet.</template>
                        <template v-else-if="sw.state.lookup === 'failed'">Looking it up failed.</template>
                    </p>
                </div>
                <div class="notice-actions">
                    <button type="button" class="btn sm" :disabled="sw.state.lookup === 'checking'" @click="lookUp">
                        {{ sw.state.lookup === 'checking' ? 'Checking…' : 'Check outcome' }}
                    </button>
                    <button type="button" class="btn sm ghost" @click="sw.open(service, sw.state.intent.target)">Details</button>
                </div>
            </div>

            <div v-if="poller.gone.value" class="notice warning" role="alert">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p><strong>This service is no longer available.</strong> It was removed or is outside your authorized inventory. The data below is the last that was read.</p>
                </div>
            </div>

            <div v-if="service.state === 'Halted'" class="notice danger" role="status" data-testid="halted">
                <AppIcon name="halt" />
                <div class="notice-body">
                    <p>
                        <strong>This operation is halted<template v-if="current?.phase"> at {{ phaseLabel(current.phase).toLowerCase() }}</template>.</strong>
                        <template v-if="failedAction"> {{ failedAction.label }}: {{ failedAction.summary ?? 'the check did not pass.' }}</template>
                        The verified site has not changed. This console cannot resume, retry or cancel it.
                    </p>
                </div>
            </div>

            <div v-if="current && awaitingApproval(current)" class="notice warning" role="status" data-testid="awaiting-approval">
                <AppIcon name="lock" />
                <div class="notice-body">
                    <p>
                        <strong>Emergency failover is waiting for recovery-point approval.</strong> The source is fenced. KFM promotes nothing until an operator
                        approves the exact recorded recovery point on the operation page.
                    </p>
                </div>
                <div class="notice-actions">
                    <RouterLink class="btn sm" :to="operationPath(namespace, name, current.id)">Open operation <AppIcon name="chevron-right" /></RouterLink>
                </div>
            </div>

            <div v-if="service.state === 'Unknown'" class="notice warning" role="status">
                <AppIcon name="help" />
                <div class="notice-body">
                    <p><strong>State is unknown.</strong> The coordinator has no verified state for this service, so switchovers are unavailable.</p>
                </div>
            </div>

            <section class="card" aria-labelledby="serving-h">
                <div class="card-header">
                    <h2 id="serving-h">Serving state</h2>
                </div>
                <div class="card-body">
                    <SiteFlow :service="service" :operation="current" />
                </div>
            </section>

            <section v-if="current" class="card" aria-labelledby="current-h">
                <div class="card-header">
                    <div>
                        <h2 id="current-h">Current operation</h2>
                        <p>
                            {{ modeBadge(current.mode).label }} · {{ siteLabel(current.target) }} target · requested
                            <time :datetime="current.requestedAt">{{ formatAge(current.requestedAt, now) }}</time>
                        </p>
                    </div>
                    <div class="header-actions">
                        <StatusTag :badge="modeBadge(current.mode)" />
                        <StatusTag :badge="operationStateBadge(current.state)" />
                        <RouterLink class="btn sm" :to="operationPath(namespace, name, current.id)">Open <AppIcon name="chevron-right" /></RouterLink>
                    </div>
                </div>
                <div class="card-body"><ActionSteps :operation="current" :namespace="namespace" :name="name" /></div>
            </section>

            <section class="card" aria-labelledby="sites-h">
                <div class="card-header">
                    <div>
                        <h2 id="sites-h">Sites</h2>
                        <p>Kubernetes endpoint observations for each site.</p>
                    </div>
                </div>
                <div class="table-wrap">
                    <table class="data">
                        <caption class="sr-only">Site observations for {{ service.label }}</caption>
                        <thead>
                            <tr>
                                <th scope="col">Site</th>
                                <th scope="col">Role</th>
                                <th scope="col">Cluster</th>
                                <th scope="col">Readiness</th>
                                <th scope="col">Last checked</th>
                            </tr>
                        </thead>
                        <tbody>
                            <tr v-for="o in service.sites" :key="o.site">
                                <th scope="row">{{ siteLabel(o.site) }}</th>
                                <td class="roles">
                                    <SiteTag v-if="o.site === service.activeSite" :site="o.site" kind="verified" />
                                    <SiteTag v-if="requested === o.site" :site="o.site" kind="requested" />
                                    <span v-if="o.site !== service.activeSite && requested !== o.site" class="muted">Not serving</span>
                                </td>
                                <td>
                                    <code v-if="o.clusterId">{{ o.clusterId }}</code
                                    ><span v-else class="muted">Unknown</span>
                                </td>
                                <td>
                                    <StatusTag :badge="observationBadge(o)" />
                                    <p v-if="isStaleObservation(o)" class="muted hint" data-testid="readiness-stale">{{ STALE_READINESS_HINT }}</p>
                                    <p v-if="o.message" class="muted hint" data-testid="readiness-message">{{ o.message }}</p>
                                    <p v-else-if="readinessBadge(o.readiness).hint && o.readiness !== 'Ready'" class="muted hint">{{ readinessBadge(o.readiness).hint }}</p>
                                </td>
                                <td class="nowrap">
                                    <time v-if="o.observedAt" :datetime="o.observedAt" :title="formatDateTime(o.observedAt)">{{ formatAge(o.observedAt, now) }}</time>
                                    <span v-else class="muted">Never</span>
                                    <span v-if="isStaleObservation(o)" class="stale-note"><AppIcon name="alert-triangle" />Not refreshed</span>
                                </td>
                            </tr>
                        </tbody>
                    </table>
                </div>
            </section>

            <section class="card" aria-labelledby="recent-h">
                <div class="card-header">
                    <div>
                        <h2 id="recent-h">Recent operations</h2>
                        <p>Newest first.</p>
                    </div>
                    <RouterLink class="btn sm" :to="{ name: 'timeline', params: { namespace, name } }">Full timeline <AppIcon name="chevron-right" /></RouterLink>
                </div>
                <p v-if="!recent.length" class="card-body muted">No operations have been recorded for this service.</p>
                <OperationList v-else :operations="recent" :namespace="namespace" :name="name" :current-id="service.operationId" />
                <p v-if="page?.nextCursor" class="card-body muted more">
                    Older operations are in the <RouterLink :to="{ name: 'timeline', params: { namespace, name } }">full timeline</RouterLink>.
                </p>
            </section>

            <section class="card" aria-labelledby="details-h">
                <div class="card-header"><h2 id="details-h">Details</h2></div>
                <dl class="card-body facts">
                    <div>
                        <dt>Active generation</dt>
                        <dd>{{ service.activeGeneration }}</dd>
                    </div>
                    <div>
                        <dt>Publication</dt>
                        <dd>{{ publicationLabel(service.publication) }}</dd>
                    </div>
                    <div>
                        <dt>Observed</dt>
                        <dd>
                            <time :datetime="service.observedAt">{{ formatDateTime(service.observedAt) }}</time>
                        </dd>
                    </div>
                </dl>
            </section>

            <SwitchoverChooser
                :open="chooserOpen"
                :service="service"
                :stale="poller.stale.value"
                :switchover="sw"
                @close="chooserOpen = false"
                @closed="onChooserClosed"
                @review="review"
            />
            <SwitchoverDialog :switchover="sw" />
            <ServiceYamlDialog :open="yamlOpen" :namespace="namespace" :name="name" @close="yamlOpen = false" @closed="focus(yamlTrigger)" />
        </template>
    </div>
</template>

<script lang="ts" setup>
import { computed, nextTick, onScopeDispose, ref, useTemplateRef, watch } from 'vue';
import { useRouter } from 'vue-router';
import { showToast } from '@zyno-io/vue-foundation';

import { transport } from '@/api';
import { ApiError } from '@/api/errors';
import type { Operation, OperationPage, Service, Site } from '@/api/types';
import { announce } from '@/composables/announce';
import { useSessionInfo } from '@/composables/session';
import { useSwitchover } from '@/composables/switchover';
import { usePageTitle } from '@/composables/title';
import { useNow } from '@/composables/useNow';
import { ACTIVE_POLL_MS, IDLE_POLL_MS, usePoller } from '@/composables/usePoller';
import { formatAge, formatDateTime, shortId } from '@/lib/format';
import {
    STALE_READINESS_HINT,
    isInTransition,
    isStaleObservation,
    modeBadge,
    observationBadge,
    operationStateBadge,
    phaseLabel,
    publicationLabel,
    readinessBadge,
    serviceStateBadge,
    siteLabel
} from '@/lib/labels';
import { describeError } from '@/lib/messages';
import { awaitingApproval } from '@/lib/modes';
import { operationPath } from '@/lib/operations';

import ActionSteps from '@/components/ActionSteps.vue';
import AppIcon from '@/components/AppIcon.vue';
import ErrorNotice from '@/components/ErrorNotice.vue';
import FreshnessBar from '@/components/FreshnessBar.vue';
import LoadingBlock from '@/components/LoadingBlock.vue';
import OperationList from '@/components/OperationList.vue';
import PageHeader from '@/components/PageHeader.vue';
import ServiceYamlDialog from '@/components/ServiceYamlDialog.vue';
import SiteFlow from '@/components/SiteFlow.vue';
import SiteTag from '@/components/SiteTag.vue';
import StatusTag from '@/components/StatusTag.vue';
import SwitchoverChooser from '@/components/SwitchoverChooser.vue';
import SwitchoverDialog from '@/components/SwitchoverDialog.vue';

const props = defineProps<{ namespace: string; name: string }>();
const router = useRouter();
const now = useNow();

interface Snapshot {
    service: Service;
    page: OperationPage;
    current: Operation | null;
}

const RECENT = 5;

const poller = usePoller<Snapshot>({
    async fetch(signal) {
        const t = transport();
        const [service, page] = await Promise.all([
            t.getService(props.namespace, props.name, { signal }),
            t.listOperations(props.namespace, props.name, { limit: 10 }, { signal })
        ]);
        let current = service.operationId ? (page.operations.find(o => o.id === service.operationId) ?? null) : null;
        if (service.operationId) {
            // Read the current operation directly: only that read reports its Job pods and container states. The
            // history page's copy (when present) is the fallback if the direct read fails.
            try {
                current = await t.getOperation(props.namespace, props.name, service.operationId, { signal });
            } catch (e) {
                if (e instanceof ApiError && (e.status === 401 || e.kind === 'aborted')) throw e;
            }
        }
        return { service, page, current };
    },
    interval: d => (isInTransition(d.service.state) ? ACTIVE_POLL_MS : IDLE_POLL_MS),
    onData(d, prev) {
        if (prev && prev.service.state !== d.service.state) {
            announce(`${d.service.label} is now ${serviceStateBadge(d.service.state).label.toLowerCase()}.`);
        } else if (prev?.current && d.current && prev.current.state !== d.current.state) {
            announce(`The operation is now ${operationStateBadge(d.current.state).label.toLowerCase()}.`);
        }
    }
});

const sw = useSwitchover(props.namespace, props.name);

const service = computed(() => poller.data.value?.service ?? null);
const page = computed(() => poller.data.value?.page ?? null);
const current = computed(() => poller.data.value?.current ?? null);
const recent = computed(() => (page.value?.operations ?? []).slice(0, RECENT));
const requested = computed(() => {
    const s = service.value;
    return s && (s.state === 'Queued' || s.state === 'Running' || s.state === 'Halted') ? (s.requestedSite ?? current.value?.target ?? null) : null;
});
const failedAction = computed(() => current.value?.actions.find(a => a.state === 'Failed') ?? null);

// Dialogs open one at a time. Choosing a target closes the switchover dialog first, then opens the confirmation in
// its place. Focus returns to the trigger that started the flow once the last dialog closes.
const { isOperator } = useSessionInfo();
const chooserOpen = ref(false);
const yamlOpen = ref(false);
const switchoverTrigger = useTemplateRef<HTMLButtonElement>('switchoverTrigger');
const yamlTrigger = useTemplateRef<HTMLButtonElement>('yamlTrigger');
let pendingTarget: Site | null = null;
let confirmFromChooser = false;

const focus = (el: HTMLElement | null) => void nextTick(() => el?.isConnected && el.focus());

function review(target: Site) {
    pendingTarget = target;
    chooserOpen.value = false;
}

function onChooserClosed() {
    const target = pendingTarget;
    pendingTarget = null;
    if (target && service.value) {
        sw.open(service.value, target);
        confirmFromChooser = sw.state.open;
    } else focus(switchoverTrigger.value);
}

// A confirmation opened from the switchover dialog was opened from a dialog that no longer exists, so the browser
// cannot restore focus there. Send it back to the trigger instead. Confirmations opened from the page keep the
// browser's own focus restoration.
watch(
    () => sw.state.open,
    (open, was) => {
        if (was && !open && confirmFromChooser) {
            confirmFromChooser = false;
            focus(switchoverTrigger.value);
        }
    }
);

const lookUp = () => void sw.check();

usePageTitle(() => (service.value ? service.value.label : `${props.namespace}/${props.name}`));

// Keep the confirmation dialog honest: it sees each fresh service read and whether reads are stale.
watch(
    [service, poller.stale],
    ([s, stale]) => sw.sync(s, stale),
    { immediate: true }
);
// An unresolved request that shows up in history is resolved without any further write.
watch(page, p => {
    if (p) sw.observe(p.operations);
});
// After a 412 or a lookup, read the service again right away.
watch(
    () => sw.state.refreshRequests,
    () => void poller.refresh()
);

// However a request turns out to be recorded (the POST, a lookup after an unknown outcome, the list refresh, or
// a lookup after a reload), say so. After something the operator just did, follow it to the operation page;
// when it was found in the background, only notify.
const offRecorded = sw.onRecorded((op, source) => {
    const pending =
        op.mode === 'Emergency' ? 'KFM fences the source next, then waits for recovery-point approval.' : 'KFM has not verified the switchover yet.';
    const what = op.mode === 'Emergency' ? 'Emergency failover request' : 'Request';
    const message =
        source === 'submit'
            ? `${what} recorded. ${pending}`
            : source === 'lookup'
              ? `The earlier ${what.toLowerCase()} was recorded. ${pending}`
              : `Your earlier ${what.toLowerCase()} was recorded.`;
    announce(message);
    showToast({ message, durationSecs: 6 });
    void poller.refresh();
    if (source === 'submit' || source === 'lookup') void router.push(operationPath(props.namespace, props.name, op.id));
});
onScopeDispose(offRecorded);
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

.header-actions {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
}

.roles {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
}

td.roles {
    display: table-cell;

    > * {
        margin: 0 6px 4px 0;
    }
}

.hint {
    max-width: 48ch;
    margin-top: 4px;
    font-size: 12px;
}

.stale-note {
    display: flex;
    align-items: center;
    gap: 4px;
    margin-top: 4px;
    color: var(--warning);
    font-size: 12px;
}

.more {
    border-top: 1px solid var(--border);
    font-size: 12.5px;
}
</style>
