<template>
    <div class="shell">
        <a class="skip-link" href="#main-content" @click.prevent="focusMain">Skip to content</a>
        <header class="topbar">
            <div class="topbar-inner">
                <RouterLink to="/" class="brand" aria-label="Kube Failover Manager, all services">
                    <span class="brand-mark" aria-hidden="true"><AppIcon name="switch" /></span>
                    <span class="brand-name">Kube Failover Manager</span>
                </RouterLink>

                <nav class="nav" aria-label="Primary">
                    <RouterLink to="/" class="nav-link" :class="{ active: route.meta.nav === 'services' }" :aria-current="route.meta.nav === 'services' ? 'page' : undefined">Services</RouterLink>
                </nav>

                <div class="topbar-right">
                    <p v-if="auth.session" class="context">
                        <span class="tag env" :title="`Environment: ${auth.session.environment}`"><span class="sr-only">Environment: </span>{{ auth.session.environment }}</span>
                        <span class="coordinator mono"><span class="sr-only">Coordinator: </span>{{ auth.session.coordinatorClusterId }}</span>
                    </p>
                    <ThemeMenu />
                    <AccountMenu />
                </div>
            </div>
        </header>

        <slot name="banner" />

        <main id="main-content" ref="main" tabindex="-1">
            <div class="page">
                <slot />
            </div>
        </main>
    </div>
</template>

<script lang="ts" setup>
// Adapted from Thinpost's layout (Copyright (c) 2026 Signal24 LLC dba Zyno Consulting, MIT License; see ../../THINPOST-LICENSE):
// skip link, compact sticky top bar, brand mark, nav and account/theme menus. KFM replaces the app-scoped nav and
// session banner with its own environment/coordinator context.
import { ref } from 'vue';
import { useRoute } from 'vue-router';

import { auth } from '@/composables/auth';

import AccountMenu from './AccountMenu.vue';
import AppIcon from './AppIcon.vue';
import ThemeMenu from './ThemeMenu.vue';

const route = useRoute();
const main = ref<HTMLElement>();

function focusMain() {
    main.value?.focus();
}
</script>

<style lang="scss" scoped>
.shell {
    flex: 1;
    display: flex;
    flex-direction: column;
    min-width: 0;
}

.skip-link {
    position: absolute;
    left: 12px;
    top: -40px;
    z-index: 100;
    padding: 8px 12px;
    border-radius: var(--radius);
    background: var(--accent);
    color: var(--accent-text);

    &:focus {
        top: 10px;
    }
}

.topbar {
    position: sticky;
    top: 0;
    z-index: 40;
    height: var(--header-h);
    border-bottom: 1px solid var(--border);
    background: color-mix(in srgb, var(--surface) 88%, transparent);
    backdrop-filter: saturate(1.4) blur(10px);
}

.topbar-inner {
    display: flex;
    align-items: center;
    gap: 18px;
    height: 100%;
    padding: 0 16px;
}

.brand {
    display: inline-flex;
    align-items: center;
    gap: 9px;
    color: var(--text);
    font-weight: 650;
    font-size: 14px;
    letter-spacing: -0.01em;
    text-decoration: none !important;
    white-space: nowrap;
}

.brand-mark {
    display: grid;
    place-items: center;
    width: 24px;
    height: 24px;
    border-radius: 7px;
    background: var(--text);
    color: var(--bg);
    font-size: 13px;
}

.nav {
    display: flex;
    gap: 2px;
}

.nav-link {
    padding: 6px 10px;
    border-radius: var(--radius-sm);
    color: var(--text-2);
    font-size: 13px;
    font-weight: 500;
    text-decoration: none !important;

    &:hover {
        background: var(--surface-2);
        color: var(--text);
    }

    &.active {
        background: var(--surface-3);
        color: var(--text);
    }
}

.topbar-right {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
    margin-left: auto;

    :deep(.icon-trigger) {
        justify-content: center;
        width: 32px;
        padding: 0;
    }
}

.context {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    margin-right: 6px;
    color: var(--text-3);
    font-size: 12px;
}

.env {
    font-weight: 600;
}

.coordinator {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
}

main {
    flex: 1;
    display: flex;
    flex-direction: column;
    min-width: 0;

    &:focus {
        outline: none;
    }
}

@media (max-width: 900px) {
    .coordinator {
        display: none;
    }
}

@media (max-width: 640px) {
    .topbar-inner {
        gap: 8px;
        padding: 0 10px;
    }

    .brand-name {
        display: none;
    }
}
</style>
