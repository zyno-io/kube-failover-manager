<template>
    <span class="tag" :class="badge.tone === 'neutral' ? undefined : badge.tone">
        <AppIcon :name="badge.icon" />{{ badge.label }}
    </span>
</template>

<script lang="ts" setup>
import type { Badge } from '@/lib/labels';

import AppIcon from './AppIcon.vue';

// Status is always icon plus text, so it never depends on colour alone.
defineProps<{ badge: Badge }>();
</script>
