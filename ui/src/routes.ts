import type { RouteLocationNormalized, RouteRecordRaw } from 'vue-router';

// Kubernetes DNS-1123 labels, as in the OpenAPI path parameters. vue-router param patterns cannot contain
// groups, so the route matches a plain character class and `validServiceParams` enforces the full rule.
const DNS_LABEL = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/;
const SERVICE = '/services/:namespace([a-z0-9-]{1,63})/:name([a-z0-9-]{1,63})';
const UUID = '[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}';

declare module 'vue-router' {
    interface RouteMeta {
        nav?: 'services';
        title?: string;
    }
}

export const validServiceParams = (p: { namespace?: unknown; name?: unknown }): boolean =>
    typeof p.namespace === 'string' && typeof p.name === 'string' && DNS_LABEL.test(p.namespace) && DNS_LABEL.test(p.name);

/** A URL that looks like a service but is not a valid namespace/name is simply not found. */
const guardService = (to: RouteLocationNormalized) =>
    validServiceParams(to.params) || { name: 'not-found', params: { pathMatch: to.path.slice(1).split('/') }, query: to.query, hash: to.hash };

export const routes: RouteRecordRaw[] = [
    { path: '/', name: 'inventory', component: () => import('@/views/InventoryView.vue'), meta: { nav: 'services', title: 'Services' } },
    { path: SERVICE, name: 'service', component: () => import('@/views/ServiceView.vue'), props: true, beforeEnter: guardService, meta: { nav: 'services', title: 'Service' } },
    {
        path: `${SERVICE}/operations`,
        name: 'timeline',
        component: () => import('@/views/TimelineView.vue'),
        props: true,
        beforeEnter: guardService,
        meta: { nav: 'services', title: 'Operations' }
    },
    {
        path: `${SERVICE}/operations/:operationId(${UUID})`,
        name: 'operation',
        component: () => import('@/views/OperationView.vue'),
        props: true,
        beforeEnter: guardService,
        meta: { nav: 'services', title: 'Operation' }
    },
    { path: '/:pathMatch(.*)*', name: 'not-found', component: () => import('@/views/NotFoundView.vue'), meta: { title: 'Not found' } }
];
