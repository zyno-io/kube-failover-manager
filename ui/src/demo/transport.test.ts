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
        const failover = s.sites.find(x => x.site === 'Failover');
        expect(failover?.readiness).toBe('NotReady');
        // A single ready endpoint makes a site Ready, so a NotReady site never reports one.
        expect(failover?.message).toBe('No ready endpoints observed.');
    });
});

const emergency = (ns: string, name: string, target: Site, ifMatch: string, requestId = newRequestId()) =>
    run(t.submitOperation(ns, name, { ifMatch, body: { requestId, mode: 'Emergency', target } }));
const approve = (ns: string, name: string, id: string, ifMatch: string, recoveryPointId: string) =>
    run(t.approveRecoveryPoint(ns, name, id, { ifMatch, body: { recoveryPointId } }));
const opOf = (ns: string, name: string, id: string) => run(t.getOperation(ns, name, id));

/** Advance until the emergency operation has recorded its point and is waiting for approval. */
async function untilAwaiting(ns: string, name: string, id: string): Promise<Operation> {
    let op = await opOf(ns, name, id);
    for (let i = 0; i < 30 && !op.emergencyRecovery; i++) {
        await vi.advanceTimersByTimeAsync(1000);
        op = await opOf(ns, name, id);
    }
    return op;
}

describe('demo emergency failover', () => {
    it('reports emergency eligibility per target, and omits it for planned-only profiles', async () => {
        const pg = await svc('data', 'postgresql');
        expect(pg.emergencyTargets).toEqual([{ target: 'Failover', allowed: true }]);

        const redis = await svc('cache', 'redis');
        expect(redis.emergencyTargets).toEqual([{ target: 'Primary', allowed: false, reason: 'ConfigurationInvalid' }]);

        for (const [ns, name] of [
            ['data', 'pxc'],
            ['messaging', 'jetstream'],
            ['voice', 'sipbridge'],
            ['voice', 'rtpbridge']
        ] as const) {
            expect((await svc(ns, name)).emergencyTargets).toBeUndefined();
        }

        demoControls.role = 'Viewer';
        expect((await svc('data', 'postgresql')).emergencyTargets).toEqual([{ target: 'Failover', allowed: false, reason: 'ReadOnly' }]);
    });

    it('rechecks eligibility per mode on submission', async () => {
        const js = await svc('messaging', 'jetstream');
        expect(await status(emergency('messaging', 'jetstream', 'Failover', js.revision))).toBe(409);
        const redis = await svc('cache', 'redis');
        expect(await status(emergency('cache', 'redis', 'Primary', redis.revision))).toBe(409);
        const pg = await svc('data', 'postgresql');
        expect(await status(emergency('data', 'postgresql', 'Primary', pg.revision))).toBe(409);
        expect(await status(run(t.submitOperation('data', 'postgresql', { ifMatch: pg.revision, body: { requestId: newRequestId(), mode: 'Sudden' as never, target: 'Failover' } })))).toBe(400);
    });

    it('never reads back a request ID under a different mode', async () => {
        const pg = await svc('data', 'postgresql');
        const id = newRequestId();
        const ok = await emergency('data', 'postgresql', 'Failover', pg.revision, id);
        expect(ok.status).toBe(202);
        expect(ok.operation).toMatchObject({ mode: 'Emergency', target: 'Failover', state: 'Queued' });
        expect(ok.operation.revision).toBeTruthy();
        expect(ok.operation.emergencyRecovery).toBeUndefined();
        expect((await emergency('data', 'postgresql', 'Failover', pg.revision, id)).status).toBe(200);
        expect(await status(submit('data', 'postgresql', 'Failover', pg.revision, id))).toBe(409);

        // The emergency operation holds the same exclusive slot as a planned one.
        const busy = await svc('data', 'postgresql');
        expect(busy.plannedTargets.every(c => c.reason === 'Busy' || c.reason === 'AlreadyActive')).toBe(true);
        expect(busy.emergencyTargets?.every(c => !c.allowed)).toBe(true);
        expect(await status(submit('data', 'postgresql', 'Failover', busy.revision))).toBe(409);
    });

    it('stops at the recovery point until it is approved, refusing stale or wrong evidence, then succeeds', async () => {
        const pg = await svc('data', 'postgresql');
        const id = (await emergency('data', 'postgresql', 'Failover', pg.revision)).operation.id;

        let op = await untilAwaiting('data', 'postgresql', id);
        const first = op.emergencyRecovery!;
        expect(first).toMatchObject({ possibleDataLoss: expect.stringMatching(/\S/) });
        expect(first.approvedAt).toBeUndefined();
        expect(op.state).toBe('Running');

        // It waits indefinitely without approval and the verified site does not move.
        await vi.advanceTimersByTimeAsync(120_000);
        op = await opOf('data', 'postgresql', id);
        expect(op.state).toBe('Running');
        expect(op.actions.find(a => a.state === 'Running')?.label).toBe('Wait for recovery-point approval');
        expect((await svc('data', 'postgresql')).activeSite).toBe('Primary');

        // Wrong inputs are refused before anything is recorded.
        expect(await status(approve('data', 'postgresql', id, '', first.id))).toBe(428);
        expect(await status(approve('data', 'postgresql', id, op.revision!, ''))).toBe(400);
        expect(await status(approve('data', 'postgresql', 'ffffffff-ffff-4fff-8fff-ffffffffffff', op.revision!, first.id))).toBe(404);
        demoControls.role = 'Viewer';
        expect(await status(approve('data', 'postgresql', id, op.revision!, first.id))).toBe(403);
        demoControls.role = 'Operator';

        // Scenario: the point is re-recorded once, so the reviewed evidence is stale.
        expect(await status(approve('data', 'postgresql', id, op.revision!, first.id))).toBe(412);
        op = await opOf('data', 'postgresql', id);
        const second = op.emergencyRecovery!;
        expect(second.id).not.toBe(first.id);
        expect(second.position).not.toBe(first.position);
        expect(second.approvedAt).toBeUndefined();

        // The old point at the current revision is a mismatch.
        expect(await status(approve('data', 'postgresql', id, op.revision!, first.id))).toBe(409);

        const accepted = await approve('data', 'postgresql', id, op.revision!, second.id);
        expect(accepted.status).toBe(202);
        expect(accepted.operation.emergencyRecovery).toMatchObject({ id: second.id });
        expect(accepted.operation.emergencyRecovery?.approvedAt).toBeTruthy();
        // Idempotent for the same point; any other point conflicts.
        expect((await approve('data', 'postgresql', id, op.revision!, second.id)).status).toBe(200);
        expect(await status(approve('data', 'postgresql', id, op.revision!, first.id))).toBe(409);

        for (let i = 0; i < 60 && op.state !== 'Succeeded'; i++) {
            await vi.advanceTimersByTimeAsync(2000);
            op = await opOf('data', 'postgresql', id);
        }
        expect(op.state).toBe('Succeeded');
        expect(op.revision).toBeUndefined();
        expect(op.activeGenerationAfter).toBe(15);
        expect(op.actions.every(a => a.state === 'Succeeded')).toBe(true);
        const after = await svc('data', 'postgresql');
        expect(after).toMatchObject({ state: 'Idle', activeSite: 'Failover', activeGeneration: 15 });

        // A finished operation is not awaiting approval.
        expect(await status(approve('data', 'postgresql', id, 'x', second.id))).toBe(409);
    });

    it('refuses approval for a planned operation', async () => {
        const pg = await svc('data', 'postgresql');
        const id = (await submit('data', 'postgresql', 'Failover', pg.revision)).operation.id;
        await vi.advanceTimersByTimeAsync(5000);
        const op = await opOf('data', 'postgresql', id);
        expect(await status(approve('data', 'postgresql', id, op.revision!, 'rp-x'))).toBe(409);
    });
});

describe('demo action Jobs and logs', () => {
    const logs = (ns: string, name: string, opId: string, actionId: string, pod: string, container: string) => t.readActionLogs(ns, name, opId, actionId, { pod, container });

    it('reports the restore Job pulling its image, backing off, running and completing, and reads logs only once it runs', async () => {
        const js = await svc('messaging', 'jetstream');
        const id = (await submit('messaging', 'jetstream', 'Failover', js.revision)).operation.id;
        const seen: string[] = [];
        let refused: number | string = 0;
        let text = '';
        for (let i = 0; i < 40; i++) {
            await vi.advanceTimersByTimeAsync(500);
            const op = await run(t.getOperation('messaging', 'jetstream', id));
            expect(op.actions.every(a => typeof a.id === 'string')).toBe(true);
            const restore = op.actions.find(a => a.job?.name.startsWith('nats-restore-snapshot-'));
            const pod = restore?.job?.pods?.[0];
            const c = pod?.containers[0];
            if (!restore || !pod || !c) continue;
            expect(c.image).toBe('registry.demo.invalid/kfm/nats-restore:2.10');
            expect(restore.job!.grafanaLogsUrl).toMatch(/^https:\/\/grafana\.demo\.invalid\/explore\?/);
            const label = c.state === 'Waiting' ? c.reason! : c.state;
            if (seen.at(-1) !== label) seen.push(label);
            if (c.state === 'Waiting' && !refused) refused = await status(logs('messaging', 'jetstream', id, restore.id!, pod.name, c.name));
            if (c.state === 'Running') text = (await run(logs('messaging', 'jetstream', id, restore.id!, pod.name, c.name))).text;
        }
        expect(seen).toEqual(['ContainerCreating', 'ErrImagePull', 'ImagePullBackOff', 'Running', 'Terminated']);
        expect(refused).toBe(409);
        expect(text).toMatch(/^\d{4}-\d\d-\d\dT[\d:.]+Z Fetching snapshot/);
    });

    it('serves the halted PXC check Job logs to Operators only, and never for unknown pods or finished operations', async () => {
        const pxc = await svc('data', 'pxc');
        const op = await run(t.getOperation('data', 'pxc', pxc.operationId!));
        const quorum = op.actions.find(a => a.state === 'Failed')!;
        const pod = quorum.job!.pods![0]!;
        expect(pod.phase).toBe('Failed');
        expect(pod.containers[0]).toMatchObject({ name: 'quorum-check', state: 'Terminated', reason: 'Error' });
        const read = await run(logs('data', 'pxc', op.id, quorum.id!, pod.name, 'quorum-check'));
        expect(read.text).toContain('ERROR: quorum was not reached within 90 s.');

        expect(await status(logs('data', 'pxc', op.id, quorum.id!, 'other-pod', 'quorum-check'))).toBe(404);
        expect(await status(logs('data', 'pxc', op.id, quorum.id!, pod.name, 'other'))).toBe(404);
        expect(await status(logs('data', 'pxc', op.id, op.actions[0]!.id!, pod.name, 'quorum-check'))).toBe(404);

        // A list reports only Job names, like the server; the live operation's pods come from getOperation.
        const listed = (await run(t.listOperations('data', 'pxc', {}))).operations;
        expect(listed.find(o => o.id === op.id)!.actions.find(a => a.id === quorum.id)!.job).toEqual({ name: quorum.job!.name });
        const history = listed.filter(o => o.id !== op.id);
        const withJob = history.find(o => o.actions.some(a => a.job))!;
        const finished = await run(t.getOperation('data', 'pxc', withJob.id));
        const recorded = finished.actions.find(a => a.job)!;
        expect(recorded.job!.pods).toBeUndefined();
        expect(recorded.job!.grafanaLogsUrl).toBeTruthy();
        expect(await status(logs('data', 'pxc', finished.id, recorded.id!, 'x', 'quorum-check'))).toBe(404);
        // Older records predate action IDs and Job details and still read as they did.
        expect(history.some(o => o.actions.every(a => a.id === undefined && a.job === undefined))).toBe(true);

        demoControls.role = 'Viewer';
        expect(await status(logs('data', 'pxc', op.id, quorum.id!, pod.name, 'quorum-check'))).toBe(403);
    });
});
