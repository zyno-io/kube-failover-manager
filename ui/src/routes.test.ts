import { createMemoryHistory, createRouter, type RouteRecordRaw } from 'vue-router';
import { describe, expect, it } from 'vitest';

import type { Operation } from './api/types';
import { safeReturnPath } from './lib/format';
import { mergeOperations } from './lib/operations';
import { routes } from './routes';

// Components are stubbed: this tests matching and guards, not rendering.
const stub = { render: () => null };
const router = () => createRouter({ history: createMemoryHistory(), routes: routes.map(r => ({ ...r, component: stub }) as RouteRecordRaw) });
const UUID = '0b0a7f8e-2a54-4c5e-9a53-3f7d1c2b4e11';

async function go(path: string) {
    const r = router();
    await r.push(path);
    return r.currentRoute.value;
}

describe('routes', () => {
    it('gives the inventory, service, timeline and operation direct URLs', async () => {
        const inventory = await go('/');
        expect(inventory.name).toBe('inventory');
        const service = await go('/services/data/postgresql');
        expect(service.name).toBe('service');
        expect(service.params).toEqual({ namespace: 'data', name: 'postgresql' });
        const timeline = await go('/services/data/postgresql/operations');
        expect(timeline.name).toBe('timeline');
        const op = await go(`/services/data/postgresql/operations/${UUID}`);
        expect(op.name).toBe('operation');
        expect(op.params.operationId).toBe(UUID);
    });

    it('treats anything that is not a valid namespace, name or operation ID as not found', async () => {
        const invalidPaths = [
            '/services/Data/postgresql',
            '/services/data/-bad',
            '/services/data/bad-/operations',
            '/services/data/postgresql/operations/not-a-uuid',
            '/nope'
        ];
        for (const path of invalidPaths) {
            const route = await go(path);
            expect(route.name).toBe('not-found');
        }
    });
});

describe('helpers', () => {
    it('only returns same-origin console paths for sign-in return', () => {
        expect(safeReturnPath('/services/data/pxc')).toBe('/services/data/pxc');
        expect(safeReturnPath('//evil.example')).toBe('/');
        expect(safeReturnPath('https://evil.example')).toBe('/');
        expect(safeReturnPath('/\\evil')).toBe('/');
    });

    it('merges operation pages newest first without duplicates, preferring the first list', () => {
        const mk = (id: string, at: string, state: Operation['state']): Operation => ({ id, mode: 'Planned', target: 'Failover', state, requestedAt: at, actions: [] });
        const merged = mergeOperations([mk('b', '2026-01-02T00:00:00Z', 'Running')], [mk('b', '2026-01-02T00:00:00Z', 'Queued'), mk('a', '2026-01-01T00:00:00Z', 'Succeeded')]);
        expect(merged.map(o => o.id)).toEqual(['b', 'a']);
        expect(merged[0]!.state).toBe('Running');
    });
});
