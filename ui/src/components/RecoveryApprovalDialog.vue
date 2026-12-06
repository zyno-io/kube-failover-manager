<template>
    <ModalDialog :open="state.open" :title="title" :locked="submitting" :described-by="descId" @close="ap.close()">
        <!-- Review and pending -->
        <template v-if="(state.step === 'review' || state.step === 'submitting') && ev">
            <div v-if="state.error" class="notice danger" role="alert" data-testid="approval-error">
                <AppIcon name="alert-circle" />
                <div class="notice-body">
                    <p>
                        <strong>{{ state.error.title }}</strong> {{ state.error.message }}
                    </p>
                </div>
            </div>
            <div v-if="state.changed" class="notice warning" role="alert" data-testid="approval-changed">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p v-if="state.awaitingRefresh"><strong>The recovery evidence is stale.</strong> Reading the operation again. Nothing was approved.</p>
                    <p v-else><strong>The recovery point changed.</strong> The details below are the current point. Review them and confirm again.</p>
                </div>
            </div>

            <dl class="confirm-facts">
                <div>
                    <dt>Service</dt>
                    <dd>
                        <strong>{{ service?.label ?? name }}</strong> <code>{{ namespace }}/{{ name }}</code>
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
                    <dt>Operation</dt>
                    <dd>
                        <code>{{ shortId(ev.operationId) }}</code> <span class="muted">emergency failover</span>
                        <template v-if="state.live"> to <SiteTag :site="state.live.target" kind="requested" /></template>
                    </dd>
                </div>
                <div>
                    <dt>Recovery point</dt>
                    <dd><code data-testid="approve-point">{{ ev.point.id }}</code></dd>
                </div>
                <div>
                    <dt>Durable position</dt>
                    <dd><code data-testid="approve-position">{{ ev.point.position }}</code></dd>
                </div>
                <div>
                    <dt>Data loss</dt>
                    <dd>
                        <span class="tag danger"><AppIcon name="alert-triangle" />Possible data loss</span>
                        <span data-testid="approve-data-loss"> {{ ev.point.possibleDataLoss }}</span>
                    </dd>
                </div>
                <div>
                    <dt>Operation revision</dt>
                    <dd><code data-testid="approve-revision">{{ ev.revision }}</code></dd>
                </div>
            </dl>

            <p :id="descId" class="note">
                Approving lets KFM recheck the fence and promote the target from exactly this point. The approval is refused if the point or the operation changes
                first.
            </p>

            <label class="ack" data-testid="approve-ack">
                <input type="checkbox" :checked="confirmed" :disabled="ackDisabled" @change="onAck" />
                <span>
                    I approve promoting from recovery point <code>{{ ev.point.id }}</code> at durable position <code>{{ ev.point.position }}</code>, and I accept the possible data loss
                    stated above.
                </span>
            </label>

            <p v-if="block && !submitting" class="block" role="status"><AppIcon name="info" />{{ block }}</p>
        </template>

        <!-- Outcome not known -->
        <template v-else-if="state.step === 'unknown' && state.sent">
            <div class="notice warning" role="alert">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p>
                        <strong>The approval outcome is not known.</strong>
                        {{ state.error ? state.error.title : 'An approval may have been sent without a confirmed answer.' }} It has <strong>not</strong> been sent
                        again.
                    </p>
                </div>
            </div>
            <dl class="confirm-facts">
                <div>
                    <dt>Recovery point</dt>
                    <dd><code>{{ state.sent.pointId }}</code></dd>
                </div>
                <div>
                    <dt>Operation revision</dt>
                    <dd><code>{{ state.sent.revision }}</code></dd>
                </div>
            </dl>
            <p :id="descId" class="note" role="status" data-testid="approval-lookup">
                <template v-if="state.lookup === 'checking'"><AppIcon name="spinner" /> Reading the operation back…</template>
                <template v-else-if="state.lookup === 'not-applied'">
                    The operation still shows this point waiting for approval. The approval may not have been recorded. Review it again to send a new, explicitly
                    confirmed approval.
                </template>
                <template v-else-if="state.lookup === 'failed' && state.lookupError">{{ state.lookupError.title }} {{ state.lookupError.message }}</template>
                <template v-else>Read the operation back to see whether the approval was recorded.</template>
            </p>
        </template>

        <template #footer>
            <template v-if="state.step === 'unknown'">
                <button type="button" class="btn ghost" @click="ap.dismissUnknown()">Dismiss</button>
                <button v-if="state.lookup === 'not-applied'" type="button" class="btn" :disabled="reviewAgainDisabled" @click="ap.reviewAgain()">Review again</button>
                <button type="button" class="btn" data-autofocus :disabled="state.lookup === 'checking'" @click="check">
                    <AppIcon name="refresh" :class="{ spin: state.lookup === 'checking' }" />Check again
                </button>
                <button type="button" class="btn" @click="ap.close()">Close</button>
            </template>
            <template v-else>
                <button type="button" class="btn" data-autofocus :disabled="submitting" @click="ap.close()">Cancel</button>
                <button type="button" class="btn danger" :disabled="submitting || block !== null" :aria-busy="submitting" data-testid="approve-submit" @click="approve">
                    <AppIcon v-if="submitting" name="spinner" />
                    {{ submitting ? 'Approving…' : 'Approve recovery point' }}
                </button>
            </template>
        </template>
    </ModalDialog>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import type { Service } from '@/api/types';
import { auth } from '@/composables/auth';
import type { RecoveryApproval } from '@/composables/recoveryApproval';
import { useSessionInfo } from '@/composables/session';
import { shortId } from '@/lib/format';

import AppIcon from './AppIcon.vue';
import ModalDialog from './ModalDialog.vue';
import SiteTag from './SiteTag.vue';

const props = defineProps<{ approval: RecoveryApproval; service: Service | null; namespace: string; name: string }>();

const ap = props.approval;
const state = ap.state;
const { environment, coordinator } = useSessionInfo();

const descId = `approve-desc-${props.namespace}-${props.name}`;
const ev = computed(() => state.evidence);
const submitting = computed(() => state.step === 'submitting');
const confirmed = computed(() => ap.confirmed.value);
const block = computed(() => ap.approveBlock.value);
const isOperator = computed(() => auth.session?.user.role === 'Operator');
const ackDisabled = computed(() => submitting.value || state.awaitingRefresh || state.stale || !state.live || !isOperator.value);
const reviewAgainDisabled = computed(() => state.stale || !isOperator.value);
const title = computed(() => (state.step === 'unknown' ? 'Approval outcome unknown' : 'Approve recovery point'));

function onAck(e: Event) {
    ap.confirm((e.target as HTMLInputElement).checked);
}
const approve = () => void ap.approve();
const check = () => void ap.check();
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
    align-items: flex-start;
    gap: 8px;
    color: var(--text);
    font-weight: 500;
    cursor: pointer;

    input {
        margin-top: 3px;
    }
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
