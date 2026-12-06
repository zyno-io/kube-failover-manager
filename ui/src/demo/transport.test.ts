import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '@/api/errors';
import type { Operation, Service, Site } from '@/api/types';
import { newRequestId } from '@/lib/uuid';

import { demoControls, demoTransport as t, resetDemo } from './transport';

// The demo transport must behave like the documented API: same DTOs, same status codes.

/** Run a transport call under fake timers (it has simulated latency). */
async function run<T>(p: Promise<T>): Promise<T> {
    const guarded = p.then(
        v => ({ ok: true as const, v }),
        e => ({ ok: false as const, e })
    );
    await vi.advanceTimersByTimeAsync(300);
    const r = await guarded;
    if (!r.ok) throw r.e;
    return r.v;
}

const status = async (p: Promise<unknown>) => {
    try {
        await run(p);
        return 0;
    } catch (e) {
        return e instanceof ApiError ? (e.status ?? e.kind) : 'unexpected';
    }
};

const svc = (ns: string, name: string) => run(t.getService(ns, name));
const submit = (ns: string, name: string, target: Site, ifMatch: string, requestId = newRequestId()) =>
    run(t.submitOperation(ns, name, { ifMatch, body: { requestId, mode: 'Planned', target } }));

beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
    resetDemo();
});

afterEach(() => {
    vi.useRealTimers();
});

describe('demo transport', () => {
    it('lists PostgreSQL, PXC, Redis, JetStream, SIPbridge and RTPbridge', async () => {
        const list = await run(t.listServices());
        expect(list.services.map(s => s.label)).toEqual(['PostgreSQL', 'PXC', 'Redis', 'JetStream', 'SIPbridge', 'RTPbridge']);
        const pxc = list.services.find(s => s.label === 'PXC')!;
        expect(pxc.state).toBe('Halted');
        expect(pxc.requestedSite).toBe('Failover');
        expect(pxc.activeSite).toBe('Primary');
        for (const s of list.services) expect(s.revision).toMatch(/^".+"$/);
    });

    it('answers the documented status codes for a submission', async () => {
        const pg = await svc('data', 'postgresql');
        expect(await status(submit('data', 'postgresql', 'Failover', ''))).toBe(428);
        expect(await status(submit('data', 'postgresql', 'Failover', '"stale"'))).toBe(412);
        expect(await status(submit('nope', 'postgresql', 'Failover', pg.revision))).toBe(404);
        expect(await status(submit('data', 'postgresql', 'Primary', pg.revision))).toBe(409); // already active

        const ok = await submit('data', 'postgresql', 'Failover', pg.revision, 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa');
        expect(ok.status).toBe(202);
        expect(ok.location).toBe('/api/v1/services/data/postgresql/operations/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa');
        expect(ok.operation).toMatchObject({ mode: 'Planned', target: 'Failover', state: 'Queued' });

        // Same ID and target reads back (200); same ID with another target conflicts.
        const again = await submit('data', 'postgresql', 'Failover', pg.revision, ok.operation.id);
        expect(again.status).toBe(200);
        expect(await status(submit('data', 'postgresql', 'Primary', pg.revision, ok.operation.id))).toBe(409);

        // The service now holds the slot: busy, with the requested site distinct from the verified one.
        const busy = await svc('data', 'postgresql');
        expect(busy.state).toBe('Queued');
        expect(busy.activeSite).toBe('Primary');
        expect(busy.requestedSite).toBe('Failover');
        expect(busy.plannedTargets.every(c => !c.allowed && c.reason === 'Busy')).toBe(true);
        expect(await status(submit('data', 'postgresql', 'Failover', busy.revision))).toBe(409);
    });

    it('refuses writes for a read-only account, and reads when signed out or during an outage', async () => {
        demoControls.role = 'Viewer';
        const s = await svc('data', 'postgresql');
        expect(s.plannedTargets.every(c => c.reason === 'ReadOnly')).toBe(true);
        expect(await status(submit('data', 'postgresql', 'Failover', s.revision))).toBe(403);
        demoControls.role = 'Operator';

        demoControls.outage = true;
        expect(await status(t.getService('data', 'postgresql'))).toBe(503);
        demoControls.outage = false;

        await run(t.signOut());
        expect(await status(t.listServices())).toBe(401);
        await run(t.startSignIn('/'));
        expect(await status(t.listServices())).toBe(0);
    });

    it('moves a planned failover through its steps to a verified success that persists', async () => {
        const pg = await svc('data', 'postgresql');
        const accepted = await submit('data', 'postgresql', 'Failover', pg.revision);

        const states: Operation['state'][] = [];
        let op: Operation = accepted.operation;
        for (let i = 0; i < 60 && op.state !== 'Succeeded'; i++) {
            await vi.advanceTimersByTimeAsync(2000);
            op = await run(t.getOperation('data', 'postgresql', accepted.operation.id));
            if (states.at(-1) !== op.state) states.push(op.state);
        }
        expect(states).toEqual(['Queued', 'Running', 'Succeeded']);
        expect(op.actions.every(a => a.state === 'Succeeded' && a.summary)).toBe(true);
        expect(op.activeGenerationBefore).toBe(14);
        expect(op.activeGenerationAfter).toBe(15);

        const after = await svc('data', 'postgresql');
        expect(after).toMatchObject({ state: 'Idle', activeSite: 'Failover', activeGeneration: 15 });
        expect(after.operationId).toBeUndefined();
        expect(after.revision).not.toBe(pg.revision);
        // Failback is now the offered target.
        expect(after.plannedTargets.find(c => c.target === 'Primary')?.allowed).toBe(true);
    });

    it('lets Redis fail back to Primary', async () => {
        const redis = await svc('cache', 'redis');
        expect(redis.activeSite).toBe('Failover');
        expect(redis.plannedTargets.find(c => c.target === 'Primary')?.allowed).toBe(true);
        const r = await submit('cache', 'redis', 'Primary', redis.revision);
        expect(r.status).toBe(202);
    });

    it('halts JetStream at verification without moving the verified site', async () => {
        const js = await svc('messaging', 'jetstream');
        const accepted = await submit('messaging', 'jetstream', 'Failover', js.revision);
        await vi.advanceTimersByTimeAsync(60_000);
        const op = await run(t.getOperation('messaging', 'jetstream', accepted.operation.id));
        expect(op.state).toBe('Halted');
        expect(op.actions.at(-1)).toMatchObject({ state: 'Failed' });
        expect(op.actions.at(-1)?.summary).toBeTruthy();
        const after = await svc('messaging', 'jetstream');
        expect(after).toMatchObject({ state: 'Halted', activeSite: 'Primary', activeGeneration: 21 });
        expect(after.operationId).toBe(accepted.operation.id);
    });

    it('rejects SIPbridge once as stale, then accepts the reconfirmed revision', async () => {
        const first = await svc('voice', 'sipbridge');
        expect(await status(submit('voice', 'sipbridge', 'Failover', first.revision))).toBe(412);
        const fresh = await svc('voice', 'sipbridge');
        expect(fresh.revision).not.toBe(first.revision);
        const accepted = await submit('voice', 'sipbridge', 'Failover', fresh.revision);
        expect(accepted.status).toBe(202);
    });

    it('records the RTPbridge request but loses the first response, so it can only be found by lookup', async () => {
        const rtp = await svc('voice', 'rtpbridge');
        const id = newRequestId();
        expect(await status(submit('voice', 'rtpbridge', 'Failover', rtp.revision, id))).toBe('network');
        const found = await run(t.getOperation('voice', 'rtpbridge', id));
        expect(found).toMatchObject({ id, target: 'Failover' });
    });

    it('paginates history newest first with a stable cursor and no duplicates', async () => {
        const seen: Operation[] = [];
        let cursor: string | undefined;
        let pages = 0;
        do {
            const page = await run(t.listOperations('data', 'postgresql', { cursor, limit: 25 }));
            seen.push(...page.operations);
            cursor = page.nextCursor;
            pages++;
        } while (cursor && pages < 10);
        expect(pages).toBeGreaterThan(1);
        expect(seen.length).toBeGreaterThan(25);
        expect(new Set(seen.map(o => o.id)).size).toBe(seen.length);
        const times = seen.map(o => Date.parse(o.requestedAt));
        expect([...times].sort((a, b) => b - a)).toEqual(times);
        expect(seen.some(o => o.state === 'Failed')).toBe(true);
        expect(await status(t.listOperations('data', 'postgresql', { cursor: 'after:nope' }))).toBe(400);
        expect(await status(t.listOperations('data', 'postgresql', { limit: 0 }))).toBe(400);
    });

    it('keeps a service the same object shape the generated types describe', async () => {
        const s: Service = await svc('data', 'pxc');
        expect(s.sites.map(x => x.site).sort()).toEqual(['Failover', 'Primary']);
        expect(s.sites.find(x => x.site === 'Failover')?.readiness).toBe('NotReady');
    });
});
