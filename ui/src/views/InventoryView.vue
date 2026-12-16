<template>
    <div class="view">
        <PageHeader>
            <template #title>Services</template>
        </PageHeader>

        <FreshnessBar
            :stale="poller.stale.value"
            :fetching="poller.fetching.value"
            :error="poller.error.value"
            :last-success-at="poller.lastSuccessAt.value"
            :next-attempt-at="poller.nextAttemptAt.value"
            :observed-at="data?.observedAt"
            @refresh="poller.refresh()"
        />

        <LoadingBlock v-if="!data && !poller.error.value" label="Loading services" />
        <ErrorNotice v-else-if="!data && poller.error.value" :description="describeError(poller.error.value)" retry-label="Try again" @retry="poller.refresh()" />

        <template v-if="data">
            <dl class="summary" aria-label="Inventory summary">
                <div>
                    <dt>Services</dt>
                    <dd>{{ data.services.length }}</dd>
                </div>
                <div>
                    <dt>In transition</dt>
                    <dd>{{ counts.transition }}</dd>
                </div>
                <div>
                    <dt>Halted</dt>
                    <dd :class="{ bad: counts.halted > 0 }">{{ counts.halted }}</dd>
                </div>
                <div>
                    <dt>State unknown</dt>
                    <dd :class="{ warn: counts.unknown > 0 }">{{ counts.unknown }}</dd>
                </div>
            </dl>

            <div v-if="counts.halted > 0" class="notice danger" role="status">
                <AppIcon name="halt" />
                <div class="notice-body">
                    <p>
                        <strong>{{ counts.halted }} {{ counts.halted === 1 ? 'service has' : 'services have' }} a halted operation.</strong> A required check stopped the transition. Open the service to see which
                        step.
                    </p>
                </div>
            </div>

            <section v-if="!data.services.length" class="card" aria-labelledby="empty-h">
                <div class="card-body empty">
                    <h2 id="empty-h">No services to show</h2>
                    <p class="muted">Nothing is in your authorized inventory for this coordinator. If you expected a service here, ask an administrator to check your access.</p>
                </div>
            </section>

            <section v-else class="card" aria-label="Services">
                <div class="table-wrap hide-narrow">
                    <table class="data">
                        <caption class="sr-only">Services on this coordinator</caption>
                        <thead>
                            <tr>
                                <th scope="col">Service</th>
                                <th scope="col">State</th>
                                <th scope="col">Verified serving site</th>
                                <th scope="col">Requested target</th>
                                <th scope="col">Site readiness</th>
                                <th scope="col">Publication</th>
                                <th scope="col">Observed</th>
                            </tr>
                        </thead>
                        <tbody>
                            <tr v-for="s in data.services" :key="`${s.namespace}/${s.name}`">
                                <th scope="row">
                                    <RouterLink :to="{ name: 'service', params: { namespace: s.namespace, name: s.name } }" class="svc-link">{{ s.label }}</RouterLink>
                                    <span class="svc-id muted mono">{{ s.namespace }}/{{ s.name }}</span>
                                </th>
                                <td><StatusTag :badge="serviceStateBadge(s.state)" /></td>
                                <td>
                                    <SiteTag v-if="s.activeSite" :site="s.activeSite" kind="verified" />
                                    <span v-else class="tag warning"><AppIcon name="help" />Not verified</span>
                                    <span class="site-generation">Generation {{ s.activeGeneration }}</span>
                                </td>
                                <td>
                                    <template v-if="requestedOf(s)">
                                        <SiteTag :site="requestedOf(s)!" kind="requested" />
                                    </template>
                                    <span v-else class="muted">None</span>
                                </td>
                                <td>
                                    <ul class="site-rows">
                                        <li v-for="o in s.sites" :key="o.site" :class="{ stale: isStaleObservation(o) }">
                                            <StatusTag :badge="siteReadiness(o)" :title="readinessDetail(o)" />
                                            <span class="site-checked">
                                                <template v-if="o.observedAt">
                                                    checked <time :datetime="o.observedAt" :title="formatDateTime(o.observedAt)">{{ formatAge(o.observedAt, now) }}</time>
                                                </template>
                                                <template v-else>never checked</template>
                                            </span>
                                        </li>
                                    </ul>
                                </td>
                                <td class="nowrap">{{ publicationLabel(s.publication) }}</td>
                                <td class="nowrap">
                                    <time :datetime="s.observedAt" :title="formatDateTime(s.observedAt)">{{ formatAge(s.observedAt, now) }}</time>
                                </td>
                            </tr>
                        </tbody>
                    </table>
                </div>

                <ul class="cards show-narrow">
                    <li v-for="s in data.services" :key="`${s.namespace}/${s.name}`" class="svc-card">
                        <div class="svc-card-head">
                            <div>
                                <RouterLink :to="{ name: 'service', params: { namespace: s.namespace, name: s.name } }" class="svc-link">{{ s.label }}</RouterLink>
                                <span class="svc-id muted mono">{{ s.namespace }}/{{ s.name }}</span>
                            </div>
                            <StatusTag :badge="serviceStateBadge(s.state)" />
                        </div>
                        <dl class="svc-card-facts">
                            <div>
                                <dt>Verified site</dt>
                                <dd>
                                    <SiteTag v-if="s.activeSite" :site="s.activeSite" kind="verified" />
                                    <span v-else class="tag warning"><AppIcon name="help" />Not verified</span>
                                    <span class="site-generation">Generation {{ s.activeGeneration }}</span>
                                </dd>
                            </div>
                            <div>
                                <dt>Requested target</dt>
                                <dd>
                                    <SiteTag v-if="requestedOf(s)" :site="requestedOf(s)!" kind="requested" />
                                    <span v-else class="muted">None</span>
                                </dd>
                            </div>
                            <div class="wide">
                                <dt>Site readiness</dt>
                                <dd>
                                    <ul class="site-rows">
                                        <li v-for="o in s.sites" :key="o.site" :class="{ stale: isStaleObservation(o) }">
                                            <StatusTag :badge="siteReadiness(o)" :title="readinessDetail(o)" />
                                            <span class="site-checked">
                                                <template v-if="o.observedAt">
                                                    checked <time :datetime="o.observedAt" :title="formatDateTime(o.observedAt)">{{ formatAge(o.observedAt, now) }}</time>
                                                </template>
                                                <template v-else>never checked</template>
                                            </span>
                                        </li>
                                    </ul>
                                </dd>
                            </div>
                            <div class="wide">
                                <dt>Observed</dt>
                                <dd>
                                    <time :datetime="s.observedAt">{{ formatAge(s.observedAt, now) }}</time> · {{ publicationLabel(s.publication) }}
                                </dd>
                            </div>
                        </dl>
                    </li>
                </ul>
            </section>
        </template>
    </div>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import { transport } from '@/api';
import type { Service, SiteObservation } from '@/api/types';
import { announce } from '@/composables/announce';
import { useNow } from '@/composables/useNow';
import { ACTIVE_POLL_MS, IDLE_POLL_MS, usePoller } from '@/composables/usePoller';
import { usePageTitle } from '@/composables/title';
import { formatAge, formatDateTime } from '@/lib/format';
import { type Badge, isStaleObservation, observationBadge, observationHint, publicationLabel, serviceStateBadge, siteLabel } from '@/lib/labels';
import { describeError } from '@/lib/messages';

import AppIcon from '@/components/AppIcon.vue';
import ErrorNotice from '@/components/ErrorNotice.vue';
import FreshnessBar from '@/components/FreshnessBar.vue';
import LoadingBlock from '@/components/LoadingBlock.vue';
import PageHeader from '@/components/PageHeader.vue';
import SiteTag from '@/components/SiteTag.vue';
import StatusTag from '@/components/StatusTag.vue';

usePageTitle(() => 'Services');

const now = useNow();

const poller = usePoller({
    fetch: signal => transport().listServices({ signal }),
    // Two seconds while anything is transitioning, ten otherwise.
    interval: list => (list.services.some(s => s.state === 'Queued' || s.state === 'Running') ? ACTIVE_POLL_MS : IDLE_POLL_MS),
    onData: (list, prev) => {
        if (!prev) return;
        const before = new Map(prev.services.map(s => [`${s.namespace}/${s.name}`, s.state]));
        for (const s of list.services) {
            const was = before.get(`${s.namespace}/${s.name}`);
            if (was && was !== s.state) announce(`${s.label} is now ${serviceStateBadge(s.state).label.toLowerCase()}.`);
        }
    }
});

const data = computed(() => poller.data.value);

const counts = computed(() => {
    const list = data.value?.services ?? [];
    return {
        transition: list.filter(s => s.state === 'Queued' || s.state === 'Running').length,
        halted: list.filter(s => s.state === 'Halted').length,
        unknown: list.filter(s => s.state === 'Unknown').length
    };
});

// A requested site belongs to a queued, running or halted operation only.
const requestedOf = (s: Service) => (s.state === 'Queued' || s.state === 'Running' || s.state === 'Halted' ? (s.requestedSite ?? null) : null);
const siteReadiness = (o: SiteObservation): Badge => {
    const b = observationBadge(o);
    // "Primary ready", or "Primary stale: ready" when the last result could not be refreshed.
    return { ...b, label: `${siteLabel(o.site)} ${b.label.toLowerCase()}` };
};
/**
 * Tooltip text: whether the result is stale, the coordinator's observation message (else what the readiness value
 * means), and when the site was last checked successfully. Endpoint evidence only.
 */
const readinessDetail = (o: SiteObservation): string => {
    const checked = o.observedAt ? `Last successful check: ${formatDateTime(o.observedAt)}.` : 'No successful check yet.';
    const hint = observationHint(o);
    return hint ? `${hint} ${checked}` : checked;
};
</script>

<style lang="scss" scoped>
.view {
    display: flex;
    flex-direction: column;
    gap: 16px;
    min-width: 0;
}

.summary {
    display: grid;
    grid-template-columns: repeat(4, 1fr);
    gap: 12px;
    margin: 0;

    > div {
        padding: 12px 14px;
        border: 1px solid var(--border);
        border-radius: var(--radius);
        background: var(--surface);
    }

    dt {
        color: var(--text-3);
        font-size: 12px;
    }

    dd {
        margin: 2px 0 0;
        font-size: 20px;
        font-weight: 650;
        font-variant-numeric: tabular-nums;

        &.bad {
            color: var(--danger);
        }

        &.warn {
            color: var(--warning);
        }
    }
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

.svc-link {
    display: block;
    font-weight: 600;
}

.svc-id {
    font-size: 11.5px;
}

// One compact row per site: readiness, then when it was last checked.
.site-rows {
    display: flex;
    flex-direction: column;
    gap: 5px;
    margin: 0;
    padding: 0;
    list-style: none;

    li {
        display: flex;
        align-items: center;
        gap: 8px;
        white-space: nowrap;
    }
}

.site-checked {
    color: var(--text-3);
    font-size: 11.5px;
    font-variant-numeric: tabular-nums;

    .stale & {
        color: var(--warning);
    }
}

.cards {
    display: none;
    margin: 0;
    padding: 0;
    list-style: none;
}

.svc-card {
    display: flex;
    flex-direction: column;
    gap: 10px;
    padding: 14px;
    border-bottom: 1px solid var(--border);

    &:last-child {
        border-bottom: 0;
    }
}

.svc-card-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 8px;
}

.svc-card-facts {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 8px 12px;
    margin: 0;
    font-size: 12.5px;

    dt {
        margin-bottom: 3px;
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
    .cards {
        display: block;
    }

    .summary {
        grid-template-columns: 1fr 1fr;
    }
}
</style>
