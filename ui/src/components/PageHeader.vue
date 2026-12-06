<template>
    <header class="page-header">
        <nav v-if="$slots.crumbs" class="crumbs" aria-label="Breadcrumb">
            <ol><slot name="crumbs" /></ol>
        </nav>
        <div class="title-row">
            <h1><slot name="title" /></h1>
            <div class="title-meta"><slot name="meta" /></div>
        </div>
        <p v-if="auth.session" class="context muted">
            Environment <strong>{{ auth.session.environment }}</strong> · coordinator <code>{{ auth.session.coordinatorClusterId }}</code>
        </p>
    </header>
</template>

<script lang="ts" setup>
import { auth } from '@/composables/auth';
</script>

<style lang="scss" scoped>
.page-header {
    display: flex;
    flex-direction: column;
    gap: 6px;
}

.crumbs ol {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    margin: 0;
    padding: 0;
    color: var(--text-3);
    font-size: 12.5px;
    list-style: none;

    :slotted(li:not(:last-child))::after {
        content: '/';
        margin-left: 4px;
        color: var(--text-3);
    }
}

.title-row {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px 12px;

    h1 {
        font-size: 20px;
        font-weight: 650;
        letter-spacing: -0.015em;
        overflow-wrap: anywhere;
    }
}

.title-meta {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
}

.context {
    font-size: 12.5px;
}
</style>
