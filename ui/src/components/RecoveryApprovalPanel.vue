<template>
    <section class="card" aria-labelledby="recovery-h" :aria-busy="state.step === 'submitting'" data-testid="recovery">
        <div class="card-header">
            <div>
                <h2 id="recovery-h">Recovery point</h2>
                <p>An emergency failover promotes only from a recovery point an operator approved. Approval is a separate, explicit step.</p>
            </div>
        </div>
        <div class="card-body stack">
            <p v-if="read.kind === 'none'" class="muted">No recovery point is recorded yet. KFM records it after it fences the source.</p>

            <div v-else-if="read.kind === 'invalid'" class="notice danger" role="alert" data-testid="recovery-invalid">
                <AppIcon name="alert-circle" />
                <div class="notice-body">
                    <p>
                        <strong>The recorded recovery point could not be read.</strong> It cannot be approved here, and KFM promotes nothing until a valid point is
                        recorded and approved.
                    </p>
                </div>
            </div>

            <dl v-else class="facts recovery-facts">
                <div>
                    <dt>Recovery point</dt>
                    <dd><code data-testid="recovery-id">{{ read.point.id }}</code></dd>
                </div>
                <div>
                    <dt>Durable position</dt>
                    <dd><code data-testid="recovery-position">{{ read.point.position }}</code></dd>
                </div>
                <div>
                    <dt>Data loss</dt>
                    <dd>
                        <span class="tag danger"><AppIcon name="alert-triangle" />Possible data loss</span>
                        <span data-testid="recovery-data-loss"> {{ read.point.possibleDataLoss }}</span>
                    </dd>
                </div>
                <div>
                    <dt>Approval</dt>
                    <dd>
                        <template v-if="read.point.approvedAt">
                            <span class="tag success"><AppIcon name="check" />Approved</span>
                            <span class="muted"> KFM observed the approval <time :datetime="read.point.approvedAt">{{ formatDateTime(read.point.approvedAt) }}</time>.</span>
                        </template>
                        <span v-else-if="live" class="tag warning"><AppIcon name="lock" />Waiting for approval</span>
                        <span v-else class="tag"><AppIcon name="minus" />Not approved</span>
                    </dd>
                </div>
            </dl>

            <div v-if="state.sent?.status === 'accepted'" class="notice info" role="status" data-testid="approval-accepted">
                <AppIcon name="clock" />
                <div class="notice-body">
                    <p>
                        <strong>Approval accepted, not yet applied.</strong> The approval of <code>{{ state.sent.pointId }}</code> was recorded. KFM has not reported
                        applying it yet. This page updates when it does.
                    </p>
                </div>
            </div>

            <div v-if="state.sent?.status === 'unknown' && state.step !== 'submitting'" class="notice warning" role="status" data-testid="approval-unknown">
                <AppIcon name="alert-triangle" />
                <div class="notice-body">
                    <p>
                        <strong>An approval may have been sent.</strong> Its outcome is not known and it was not sent again.
                        <template v-if="state.lookup === 'not-applied'"> The operation still shows the point waiting for approval.</template>
                    </p>
                </div>
                <div class="notice-actions">
                    <button type="button" class="btn sm" @click="ap.open()">Details</button>
                </div>
            </div>

            <div v-if="state.notice" class="notice warning" role="status">
                <AppIcon name="info" />
                <div class="notice-body">
                    <p>
                        <strong>{{ state.notice.title }}</strong> {{ state.notice.message }}
                    </p>
                </div>
            </div>

            <div v-if="awaiting" class="review-row">
                <button type="button" class="btn primary" :disabled="reviewBlock !== null" aria-describedby="recovery-why" @click="ap.open()">
                    <AppIcon name="lock" />Review recovery point…
                </button>
                <p v-if="reviewBlock" id="recovery-why" class="why">{{ reviewBlock }}</p>
            </div>
        </div>

        <RecoveryApprovalDialog :approval="ap" :service="service" :namespace="namespace" :name="name" />
    </section>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import type { Operation, Service } from '@/api/types';
import type { RecoveryApproval } from '@/composables/recoveryApproval';
import { formatDateTime } from '@/lib/format';
import { awaitingApproval, isLiveEmergency, readRecoveryPoint } from '@/lib/modes';

import AppIcon from './AppIcon.vue';
import RecoveryApprovalDialog from './RecoveryApprovalDialog.vue';

const props = defineProps<{ operation: Operation; service: Service | null; approval: RecoveryApproval; namespace: string; name: string }>();

const ap = props.approval;
const state = ap.state;

const read = computed(() => readRecoveryPoint(props.operation));
const live = computed(() => isLiveEmergency(props.operation));
const awaiting = computed(() => awaitingApproval(props.operation));
const reviewBlock = computed(() => ap.reviewBlock.value);
</script>

<style lang="scss" scoped>
.stack {
    display: flex;
    flex-direction: column;
    gap: 12px;
}

.recovery-facts code {
    color: var(--text);
    font-weight: 600;
}

.review-row {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 10px;
}

.why {
    color: var(--text-2);
    font-size: 12.5px;
}
</style>
