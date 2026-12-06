<template>
    <div class="loading" role="status" :aria-label="label">
        <span class="skeleton" style="width: 40%" />
        <span class="skeleton" style="width: 90%" />
        <span class="skeleton" style="width: 70%" />
        <span class="sr-only">{{ label }}</span>
    </div>
</template>

<script lang="ts" setup>
defineProps<{ label: string }>();
</script>

<style lang="scss" scoped>
.loading {
    display: flex;
    flex-direction: column;
    gap: 12px;
    padding: 18px;
    border: 1px solid var(--border);
    border-radius: var(--radius-lg);
    background: var(--surface);
}
</style>
