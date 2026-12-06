<template>
    <span class="site-tag" :class="kind">
        <AppIcon :name="kind === 'verified' ? 'check' : 'arrow-right'" />
        <span class="sr-only">{{ kind === 'verified' ? 'Verified serving site: ' : 'Requested target: ' }}</span>{{ siteLabel(site) }}
    </span>
</template>

<script lang="ts" setup>
import type { Site } from '@/api/types';
import { siteLabel } from '@/lib/labels';

import AppIcon from './AppIcon.vue';

// The verified serving site and the requested target are different facts; they look different
// (filled check vs outlined arrow) and are announced differently.
defineProps<{ site: Site; kind: 'verified' | 'requested' }>();
</script>

<style lang="scss" scoped>
.site-tag {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 22px;
    padding: 0 8px;
    border-radius: 5px;
    font-size: 12px;
    font-weight: 600;
    line-height: 1;
    white-space: nowrap;

    &.verified {
        border: 1px solid var(--success-border);
        background: var(--success-soft);
        color: var(--success);
    }

    &.requested {
        border: 1px dashed var(--release-border);
        background: var(--release-soft);
        color: var(--release);
    }
}
</style>
