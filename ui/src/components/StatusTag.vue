<template>
    <span class="tag" :class="badge.tone === 'neutral' ? undefined : badge.tone" :title="title">
        <AppIcon :name="badge.icon" />{{ badge.label }}
    </span>
</template>

<script lang="ts" setup>
import type { Badge } from '@/lib/labels';

import AppIcon from './AppIcon.vue';

// Status is always icon plus text, so it never depends on colour alone.
// `title` is an optional tooltip for supplementary detail; anything essential must also be visible elsewhere.
defineProps<{ badge: Badge; title?: string }>();
</script>
