<template>
    <ModalDialog :open="state.open" :title="title" :locked="submitting" :described-by="descId" @close="sw.close()">
        <!-- Review and pending -->
        <template v-if="state.step === 'review' || state.step === 'submitting'">
            <div v-if="state.error" class="notice danger" role="alert">
                <AppIcon name="alert-circle" />
                <div class="notice-body">
                    <p>
                        <strong>{{ state.error.title }}</strong> {{ state.error.message }}
                    </p>
                </div>
            </div>
            <div v-if="state.changed && !state.error" class="notice warning" role="alert">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p><strong>The service changed.</strong> The details below were updated. Review them and confirm again.</p>
                </div>
            </div>

            <dl v-if="snapshot" class="confirm-facts">
                <div>
                    <dt>Service</dt>
                    <dd>
                        <strong>{{ snapshot.label }}</strong> <code>{{ snapshot.namespace }}/{{ snapshot.name }}</code>
                    </dd>
                </div>
                <div>
                    <dt>Environment</dt>
                    <dd>
                        <strong>{{ environment }}</strong>
                        <span class="muted"> · coordinator <code>{{ coordinator }}</code></span>
                    </dd>
                </div>
                <div>
                    <dt>Verified serving site</dt>
                    <dd>
                        <SiteTag v-if="snapshot.activeSite" :site="snapshot.activeSite" kind="verified" />
                        <span v-else class="tag warning"><AppIcon name="help" />Not verified</span>
                        <span class="muted"> generation {{ snapshot.activeGeneration }}</span>
                    </dd>
                </div>
                <div>
                    <dt>Requested target</dt>
                    <dd>
                        <SiteTag v-if="state.target" :site="state.target" kind="requested" />
                        <span class="muted"> {{ state.target ? directionLabel(state.target).toLowerCase() : '' }}<template v-if="targetCluster"> to cluster <code>{{ targetCluster }}</code></template></span>
                    </dd>
                </div>
            </dl>

            <p :id="descId" class="note">
                KFM verifies the target before marking the switch complete.
            </p>

            <label v-if="state.changed" class="ack">
                <input v-model="acknowledged" type="checkbox" :disabled="submitting || state.awaitingRefresh || state.stale" />
                <span>I reviewed the updated details.</span>
            </label>

            <p v-if="block && !submitting" class="block" role="status"><AppIcon name="info" />{{ block }}</p>
        </template>

        <!-- Outcome not known -->
        <template v-else-if="state.step === 'unknown' && state.intent">
            <div class="notice warning" role="alert">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p>
                        <strong>The outcome is not known.</strong>
                        {{ state.error ? state.error.title : 'A request may have been sent without a confirmed answer.' }} The request has <strong>not</strong> been sent again.
                    </p>
                </div>
            </div>
            <dl class="confirm-facts">
                <div>
                    <dt>Requested target</dt>
                    <dd>
                        <SiteTag :site="state.intent.target" kind="requested" /> <span class="muted">for {{ state.intent.namespace }}/{{ state.intent.name }}</span>
                    </dd>
                </div>
                <div>
                    <dt>Request ID</dt>
                    <dd>
                        <code>{{ state.intent.requestId }}</code>
                    </dd>
                </div>
            </dl>

            <p :id="descId" class="note" role="status">
                <template v-if="state.lookup === 'checking'"><AppIcon name="spinner" /> Looking up this request ID…</template>
                <template v-else-if="state.lookup === 'not-found'">No operation with this request ID is recorded yet. It may still be processing, so check again shortly.</template>
                <template v-else-if="state.lookup === 'failed' && state.lookupError">{{ state.lookupError.title }} {{ state.lookupError.message }}</template>
                <template v-else>Look up the request ID to see whether it was recorded.</template>
            </p>
            <p class="note">Dismissing stops tracking this request here. If it was recorded, it still appears in the operation history.</p>
        </template>

        <template #footer>
            <template v-if="state.step === 'unknown'">
                <button type="button" class="btn ghost" @click="dismiss">Dismiss request</button>
                <button type="button" class="btn" data-autofocus :disabled="state.lookup === 'checking'" @click="lookUp">
                    <AppIcon name="refresh" :class="{ spin: state.lookup === 'checking' }" />Check again
                </button>
                <button type="button" class="btn" @click="sw.close()">Close</button>
            </template>
            <template v-else>
                <button type="button" class="btn" data-autofocus :disabled="submitting" @click="sw.close()">Cancel</button>
                <button type="button" class="btn primary" :disabled="submitting || block !== null" :aria-busy="submitting" @click="confirm">
                    <AppIcon v-if="submitting" name="spinner" />
                    {{ submitting ? 'Submitting…' : confirmLabel }}
                </button>
            </template>
        </template>
    </ModalDialog>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import { useSessionInfo } from '@/composables/session';
import type { Switchover } from '@/composables/switchover';
import { directionLabel, siteLabel } from '@/lib/labels';

import AppIcon from './AppIcon.vue';
import ModalDialog from './ModalDialog.vue';
import SiteTag from './SiteTag.vue';

const props = defineProps<{ switchover: Switchover }>();

const sw = props.switchover;
const state = sw.state;
const { environment, coordinator } = useSessionInfo();

const descId = `switch-desc-${sw.state.intent?.requestId ?? 'review'}`;
const snapshot = computed(() => state.snapshot);
const submitting = computed(() => state.step === 'submitting');
const block = computed(() => sw.confirmBlock.value);
const targetCluster = computed(() => snapshot.value?.sites.find(s => s.site === state.target)?.clusterId);
const title = computed(() => (state.step === 'unknown' ? 'Request outcome unknown' : 'Confirm planned switchover'));
const confirmLabel = computed(() => (snapshot.value && state.target ? `Switch ${snapshot.value.label} to ${siteLabel(state.target)} site` : 'Confirm'));

const acknowledged = computed({
    get: () => state.acknowledged,
    set: v => {
        state.acknowledged = v;
    }
});

// Outcomes (recorded, refused, unknown) flow through the controller; the page reacts to `onRecorded`.
const confirm = () => void sw.submit();
const lookUp = () => void sw.check();
const dismiss = () => sw.dismissUnresolved();
</script>

<style lang="scss" scoped>
.confirm-facts {
    display: flex;
    flex-direction: column;
    margin: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius);

    > div {
        display: grid;
        grid-template-columns: 150px 1fr;
        gap: 12px;
        padding: 9px 12px;
        border-bottom: 1px solid var(--border);

        &:last-child {
            border-bottom: 0;
        }
    }

    dt {
        color: var(--text-3);
        font-size: 12.5px;
    }

    dd {
        margin: 0;
        color: var(--text);
        overflow-wrap: anywhere;
    }
}

.note {
    font-size: 12.5px;
}

.ack {
    display: flex;
    align-items: center;
    gap: 8px;
    color: var(--text);
    font-weight: 500;
    cursor: pointer;
}

.block {
    display: flex;
    align-items: center;
    gap: 8px;
    color: var(--text-2);
    font-size: 12.5px;
}

@media (max-width: 520px) {
    .confirm-facts > div {
        grid-template-columns: 1fr;
        gap: 2px;
    }
}
</style>
