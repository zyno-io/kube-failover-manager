<template>
    <DropdownMenu label="Theme" trigger-class="icon-trigger">
        <template #trigger>
            <AppIcon :name="isDark ? 'moon' : 'sun'" />
            <span class="sr-only">Theme: {{ current }}</span>
        </template>
        <button v-for="o in OPTIONS" :key="o.mode" type="button" class="menu-item" role="menuitemradio" :aria-checked="mode === o.mode" @click="setMode(o.mode)">
            <AppIcon :name="o.icon" />
            {{ o.label }}
            <AppIcon v-if="mode === o.mode" name="check" class="check" />
        </button>
    </DropdownMenu>
</template>

<script lang="ts" setup>
import { computed } from 'vue';

import type { IconName } from '@/lib/labels';
import { type ThemeMode, useTheme } from '@/theme';

import AppIcon from './AppIcon.vue';
import DropdownMenu from './DropdownMenu.vue';

const { mode, isDark, setMode } = useTheme();

const OPTIONS: { mode: ThemeMode; label: string; icon: IconName }[] = [
    { mode: 'system', label: 'System', icon: 'monitor' },
    { mode: 'light', label: 'Light', icon: 'sun' },
    { mode: 'dark', label: 'Dark', icon: 'moon' }
];

const current = computed(() => OPTIONS.find(o => o.mode === mode.value)?.label ?? 'System');
</script>
