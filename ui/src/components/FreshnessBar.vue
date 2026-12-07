<template>
    <div class="fresh">
        <div class="fresh-line">
            <p class="fresh-text muted">
                <template v-if="observedAt">
                    Observed by the coordinator <time :datetime="observedAt" :title="formatDateTime(observedAt)">{{ formatAge(observedAt, now) }}</time>.
                </template>
                <template v-if="lastSuccessAt !== null">
                    Checked <time :datetime="new Date(lastSuccessAt).toISOString()" :title="formatDateTime(new Date(lastSuccessAt).toISOString())">{{ formatAge(lastSuccessAt, now) }}</time>.
                </template>
                <template v-else>Not loaded yet.</template>
            </p>
            <span v-if="stale" class="tag warning"><AppIcon name="alert-triangle" />Stale</span>
            <button type="button" class="btn sm" :disabled="fetching" :aria-busy="fetching" @click="$emit('refresh')">
                <AppIcon name="refresh" :class="{ spin: fetching }" />Refresh
            </button>
            <!-- Page actions that belong beside Refresh, such as dialog triggers. -->
            <slot name="actions" />
        </div>
        <div v-if="stale" class="notice warning" role="status">
            <AppIcon name="alert-triangle" />
            <div class="notice-body">
                <p>
                    <strong>This view may be out of date.</strong>
                    <template v-if="error"> The last read failed: {{ describeError(error).title }}</template>
                    <template v-else> It has not refreshed recently.</template>
                    <template v-if="retryIn !== null"> Trying again in {{ formatDelay(retryIn) }}.</template>
                </p>
                <p>Planned switchovers are disabled until a fresh read succeeds.</p>
            </div>
        </div>
    </div>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import type { ApiError } from '@/api/errors';
import { useNow } from '@/composables/useNow';
import { formatAge, formatDateTime, formatDelay } from '@/lib/format';
import { describeError } from '@/lib/messages';

import AppIcon from './AppIcon.vue';

const props = defineProps<{
    stale: boolean;
    fetching: boolean;
    error: ApiError | null;
    lastSuccessAt: number | null;
    nextAttemptAt: number | null;
    /** The coordinator's own observation time, when the data carries one. */
    observedAt?: string;
}>();

defineEmits<{ refresh: [] }>();

const now = useNow();
const retryIn = computed(() => (props.nextAttemptAt === null ? null : Math.max(0, props.nextAttemptAt - now.value)));
</script>

<style lang="scss" scoped>
.fresh {
    display: flex;
    flex-direction: column;
    gap: 10px;
}

.fresh-line {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    flex-wrap: wrap;
    gap: 8px 10px;
}

.fresh-text {
    flex: 1;
    min-width: 200px;
    font-size: 12px;
}
</style>
