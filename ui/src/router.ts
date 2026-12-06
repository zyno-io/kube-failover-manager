import { nextTick } from 'vue';
import { createRouter, createWebHistory } from 'vue-router';

import { routes } from './routes';

export const router = createRouter({
    history: createWebHistory('/'),
    routes,
    scrollBehavior: () => ({ top: 0 })
});

router.afterEach((to, from) => {
    document.title = `${to.meta.title ?? 'Kube Failover Manager'} · Kube Failover Manager`;
    // After an in-app navigation, move keyboard focus to the new page instead of leaving it on a removed link.
    if (from.name) void nextTick(() => document.getElementById('main-content')?.focus({ preventScroll: true }));
});
