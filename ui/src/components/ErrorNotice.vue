<template>
    <div class="notice danger" role="alert">
        <AppIcon name="alert-circle" />
        <div class="notice-body">
            <p>
                <strong>{{ description.title }}</strong> {{ description.message }}
            </p>
        </div>
        <div v-if="retryLabel" class="notice-actions">
            <button type="button" class="btn sm" @click="$emit('retry')">{{ retryLabel }}</button>
        </div>
    </div>
</template>

<script lang="ts" setup>
import type { ErrorDescription } from '@/lib/messages';

import AppIcon from './AppIcon.vue';

defineProps<{ description: ErrorDescription; retryLabel?: string }>();
defineEmits<{ retry: [] }>();
</script>
