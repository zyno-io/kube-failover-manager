<template>
    <svg
        class="icon"
        :class="{ spin: name === 'spinner' }"
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        stroke-width="2"
        stroke-linecap="round"
        stroke-linejoin="round"
        aria-hidden="true"
        focusable="false"
    >
        <path v-for="(d, i) in PATHS[name]" :key="i" :d="d" />
    </svg>
</template>

<script lang="ts" setup>
import type { IconName } from '@/lib/labels';

defineProps<{ name: IconName }>();

const circle = (cx: number, cy: number, r: number) => `M${cx - r} ${cy}a${r} ${r} 0 1 0 ${2 * r} 0a${r} ${r} 0 1 0 ${-2 * r} 0`;

// Decorative only (aria-hidden): every icon sits next to visible text.
const PATHS: Record<IconName, string[]> = {
    check: ['M20 6 9 17l-5-5'],
    x: ['M18 6 6 18M6 6l12 12'],
    'alert-circle': [circle(12, 12, 10), 'M12 8v4M12 16h.01'],
    'alert-triangle': ['M10.29 3.86 1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z', 'M12 9v4M12 17h.01'],
    info: [circle(12, 12, 10), 'M12 16v-4M12 8h.01'],
    lock: ['M5 11h14a2 2 0 0 1 2 2v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-7a2 2 0 0 1 2-2z', 'M7 11V7a5 5 0 0 1 10 0v4'],
    refresh: ['M21 12a9 9 0 1 1-3-6.7L21 8', 'M21 3v5h-5'],
    'chevron-right': ['m9 18 6-6-6-6'],
    'chevron-left': ['m15 18-6-6 6-6'],
    'chevron-down': ['m6 9 6 6 6-6'],
    menu: ['M4 6h16M4 12h16M4 18h16'],
    sun: [circle(12, 12, 4), 'M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41'],
    moon: ['M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9z'],
    monitor: ['M4 3h16a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z', 'M8 21h8M12 17v4'],
    user: ['M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2', circle(12, 7, 4)],
    'arrow-right': ['M5 12h14M12 5l7 7-7 7'],
    clock: [circle(12, 12, 10), 'M12 6v6l4 2'],
    spinner: ['M21 12a9 9 0 1 1-6.219-8.56'],
    circle: [circle(12, 12, 9)],
    minus: ['M5 12h14'],
    help: [circle(12, 12, 10), 'M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3M12 17h.01'],
    halt: ['M7.86 2h8.28L22 7.86v8.28L16.14 22H7.86L2 16.14V7.86z', 'M10 15V9M14 15V9'],
    forward: ['M5 4l10 8-10 8V4z', 'M19 5v14'],
    eye: ['M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7z', circle(12, 12, 3)],
    'log-out': ['M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4', 'M16 17l5-5-5-5M21 12H9'],
    switch: ['M8 3 4 7l4 4M4 7h16', 'M16 21l4-4-4-4M20 17H4'],
    pause: [circle(12, 12, 10), 'M10 15V9M14 15V9'],
    code: ['m16 18 6-6-6-6', 'm8 6-6 6 6 6']
};
</script>
