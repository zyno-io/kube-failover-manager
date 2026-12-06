import { beforeEach, describe, expect, it, vi } from 'vitest';

import { setTransportForTests } from '@/api';
import { ApiError } from '@/api/errors';
import type { ConsoleTransport } from '@/api/transport';
import type { Operation, Problem, RecoveryPoint } from '@/api/types';

import { auth } from './auth';
import { createRecoveryApproval } from './recoveryApproval';

const NS = 'data';
const NAME = 'postgresql';
const OP = '11111111-2222-4333-8444-555555555555';

const point = (over: Partial<RecoveryPoint> = {}): RecoveryPoint => ({ id: 'rp-1', position: '0/5D3A9F8', possibleDataLoss: 'Writes after 0/5D3A9F8 may be lost.', ...over });

function op(over: Partial<Operation> = {}): Operation {
    return {
        id: OP,
        mode: 'Emergency',
        target: 'Failover',
        state: 'Running',
        requestedAt: '2026-12-06T12:00:01Z',
        actions: [],
        revision: 'op-r1',
        emergencyRecovery: point(),
        ...over
    };
}

const refusal = (status: number, code?: string) => new ApiError('http', `status ${status}`, status, code ? ({ title: 't', status, code } as Problem) : null);

interface Fake {
    approve: ReturnType<typeof vi.fn>;
    get: ReturnType<typeof vi.fn>;
}

function install(): Fake {
    const fake: Fake = { approve: vi.fn(), get: vi.fn() };
    setTransportForTests({ demo: true, approveRecoveryPoint: fake.approve, getOperation: fake.get } as unknown as ConsoleTransport);
    return fake;
}

function opened(o: Operation = op()) {
    const ap = createRecoveryApproval(NS, NAME, OP);
    ap.sync(o, false);
    ap.open();
    return ap;
}

beforeEach(() => {
    auth.session = { user: { displayName: 'Op', role: 'Operator' }, environment: 'Staging', coordinatorClusterId: 'zc-stgfo-trusted' };
    auth.status = 'signed-in';
});

describe('recovery-point approval gating', () => {
    it('requires an explicit confirmation bound to the exact point before sending one conditional POST', async () => {
        const fake = install();
        fake.approve.mockResolvedValue({ status: 202, operation: op() });
        const ap = opened();

        expect(ap.state.step).toBe('review');
        expect(ap.state.evidence?.point.id).toBe('rp-1');
        expect(ap.confirmed.value).toBe(false);
        expect(ap.approveBlock.value).toMatch(/Tick the confirmation/);
        expect(await ap.approve()).toBeNull();
        expect(fake.approve).not.toHaveBeenCalled();

        ap.confirm(true);
        expect(ap.approveBlock.value).toBeNull();
        await ap.approve();
        expect(fake.approve).toHaveBeenCalledTimes(1);
        const [ns, name, id, args] = fake.approve.mock.calls[0]!;
        expect([ns, name, id]).toEqual([NS, NAME, OP]);
        expect(args).toEqual({ ifMatch: 'op-r1', body: { recoveryPointId: 'rp-1' } });
    });

    it('cannot be opened or sent for a read-only account', async () => {
        const fake = install();
        auth.session!.user.role = 'Viewer';
        const ap = opened();
        expect(ap.state.open).toBe(false);
        expect(ap.reviewBlock.value).toMatch(/Read-only/);
        expect(await ap.approve()).toBeNull();
        expect(fake.approve).not.toHaveBeenCalled();
    });

    it('cannot be opened or sent while the operation read is stale', async () => {
        const fake = install();
        const ap = opened();
        ap.confirm(true);
        ap.sync(op(), true);
        expect(ap.approveBlock.value).toMatch(/stale/);
        expect(await ap.approve()).toBeNull();
        expect(fake.approve).not.toHaveBeenCalled();

        ap.close();
        ap.open();
        expect(ap.state.open).toBe(false);
        expect(ap.reviewBlock.value).toMatch(/stale/i);
    });

    it.each([
        ['an empty point ID', point({ id: '' })],
        ['a missing position', point({ position: '' })],
        ['a boolean data-loss flag', { ...point(), possibleDataLoss: true } as unknown as RecoveryPoint],
        ['an empty data-loss disclosure', point({ possibleDataLoss: '  ' })],
        ['an overlong data-loss disclosure', point({ possibleDataLoss: 'x'.repeat(1025) })],
        ['an overlong position', point({ position: 'x'.repeat(513) })],
        ['an unparseable approval time', point({ approvedAt: 'not a time' })]
    ])('refuses a malformed point with %s', (_why, p) => {
        install();
        const ap = opened(op({ emergencyRecovery: p }));
        expect(ap.state.open).toBe(false);
        expect(ap.reviewBlock.value).toMatch(/could not be read/);
    });

    it('cannot be opened without an operation revision, for an approved point, or for an inactive operation', () => {
        install();
        expect(opened(op({ revision: undefined })).state.open).toBe(false);
        const approved = opened(op({ emergencyRecovery: point({ approvedAt: '2026-12-06T12:01:00Z' }) }));
        expect(approved.state.open).toBe(false);
        expect(approved.reviewBlock.value).toMatch(/already approved/);
        expect(opened(op({ state: 'Halted' })).reviewBlock.value).toMatch(/not waiting/);
        expect(opened(op({ mode: 'Planned' })).reviewBlock.value).toMatch(/not waiting/);
    });

    it('clears the confirmation and shows the new point when the point changes while reviewing', async () => {
        const fake = install();
        const ap = opened();
        ap.confirm(true);
        ap.sync(op({ revision: 'op-r2', emergencyRecovery: point({ id: 'rp-2', position: '0/5D3B120' }) }), false);

        expect(ap.state.changed).toBe(true);
        expect(ap.state.evidence?.point.id).toBe('rp-2');
        expect(ap.confirmed.value).toBe(false);
        expect(await ap.approve()).toBeNull();
        expect(fake.approve).not.toHaveBeenCalled();
    });

    it('ignores a read for a different operation ID and never sends an approval for it', async () => {
        const fake = install();
        const ap = opened();
        ap.confirm(true);
        ap.sync(op({ id: '99999999-2222-4333-8444-555555555555' }), false);
        expect(ap.state.live).toBeNull();
        expect(await ap.approve()).toBeNull();
        expect(fake.approve).not.toHaveBeenCalled();

        const other = createRecoveryApproval(NS, NAME, OP);
        other.sync(op({ id: '99999999-2222-4333-8444-555555555555' }), false);
        other.open();
        expect(other.state.open).toBe(false);
    });

    it('does not trust a success response for a different operation ID or mode', async () => {
        const fake = install();
        fake.approve.mockResolvedValue({ status: 202, operation: op({ id: '99999999-2222-4333-8444-555555555555' }) });
        fake.get.mockResolvedValue(op({ mode: 'Planned' }));
        const ap = opened();
        ap.confirm(true);
        expect(await ap.approve()).toBeNull();
        expect(ap.state.step).toBe('unknown');
        await vi.waitFor(() => expect(ap.state.lookup).toBe('failed'));
        expect(ap.state.sent?.status).toBe('unknown');
        expect(fake.approve).toHaveBeenCalledTimes(1);
    });

    it('treats a moved revision with the same point as changed evidence too', () => {
        install();
        const ap = opened();
        ap.confirm(true);
        ap.sync(op({ revision: 'op-r2' }), false);
        expect(ap.confirmed.value).toBe(false);
        expect(ap.state.evidence?.revision).toBe('op-r2');
    });
});

describe('stale or wrong evidence', () => {
    it.each([
        [412, undefined],
        [428, undefined],
        [409, 'recovery-point-mismatch']
    ])('on %s %s waits for a newer read, then requires a new confirmation', async (status, code) => {
        const fake = install();
        fake.approve.mockRejectedValue(refusal(status, code));
        const ap = opened();
        ap.confirm(true);

        expect(await ap.approve()).toBeNull();
        expect(ap.state.sent).toBeNull();
        expect(ap.state.step).toBe('review');
        expect(ap.state.error).not.toBeNull();
        expect(ap.state.awaitingRefresh).toBe(true);
        expect(ap.state.refreshRequests).toBe(1);
        expect(ap.confirmed.value).toBe(false);

        // A read that still shows the refused evidence does not reopen confirmation.
        ap.sync(op(), false);
        expect(ap.state.awaitingRefresh).toBe(true);
        ap.confirm(true);
        expect(ap.approveBlock.value).not.toBeNull();

        // The new point arrives: it must be confirmed on its own.
        ap.sync(op({ revision: 'op-r2', emergencyRecovery: point({ id: 'rp-2', position: '0/5D3B120' }) }), false);
        expect(ap.state.awaitingRefresh).toBe(false);
        expect(ap.state.evidence?.point.id).toBe('rp-2');
        expect(ap.confirmed.value).toBe(false);
        ap.confirm(true);
        fake.approve.mockResolvedValue({ status: 202, operation: op({ revision: 'op-r2', emergencyRecovery: point({ id: 'rp-2', position: '0/5D3B120' }) }) });
        await ap.approve();
        expect(fake.approve).toHaveBeenCalledTimes(2);
        expect(fake.approve.mock.calls[1]![3]).toEqual({ ifMatch: 'op-r2', body: { recoveryPointId: 'rp-2' } });
    });

    it('ends on a 409 not-awaiting-approval refusal without retrying', async () => {
        const fake = install();
        fake.approve.mockRejectedValue(refusal(409, 'not-awaiting-approval'));
        const ap = opened();
        ap.confirm(true);
        await ap.approve();
        expect(ap.state.sent).toBeNull();
        expect(ap.state.error?.title).toBeTruthy();
        expect(fake.approve).toHaveBeenCalledTimes(1);
    });

    it('does not trust a success response that describes a different point', async () => {
        const fake = install();
        fake.approve.mockResolvedValue({ status: 202, operation: op({ emergencyRecovery: point({ id: 'rp-other' }) }) });
        fake.get.mockResolvedValue(op());
        const ap = opened();
        ap.confirm(true);
        expect(await ap.approve()).toBeNull();
        expect(ap.state.step).toBe('unknown');
        await vi.waitFor(() => expect(ap.state.lookup).toBe('not-applied'));
        expect(fake.approve).toHaveBeenCalledTimes(1);
    });
});

describe('unknown outcomes and completion', () => {
    it('reads back an unknown outcome and never re-POSTs on its own', async () => {
        const fake = install();
        fake.approve.mockRejectedValue(new ApiError('network', 'dropped'));
        fake.get.mockResolvedValue(op());
        const ap = opened();
        ap.confirm(true);

        await ap.approve();
        expect(ap.state.step).toBe('unknown');
        expect(ap.state.sent).toMatchObject({ pointId: 'rp-1', status: 'unknown' });
        await vi.waitFor(() => expect(ap.state.lookup).toBe('not-applied'));
        expect(fake.get).toHaveBeenCalledWith(NS, NAME, OP);
        expect(fake.approve).toHaveBeenCalledTimes(1);
        expect(ap.reviewBlock.value).toMatch(/unknown outcome/);

        // Starting over is explicit and needs a fresh confirmation.
        ap.reviewAgain();
        expect(ap.state.step).toBe('review');
        expect(ap.state.sent).toBeNull();
        expect(ap.confirmed.value).toBe(false);
        expect(fake.approve).toHaveBeenCalledTimes(1);
    });

    it('settles an unknown outcome when the readback shows the point approved', async () => {
        const fake = install();
        fake.approve.mockRejectedValue(refusal(503));
        fake.get.mockResolvedValue(op({ emergencyRecovery: point({ approvedAt: '2026-12-06T12:02:00Z' }) }));
        const ap = opened();
        const events: string[] = [];
        ap.on(e => events.push(e));
        ap.confirm(true);
        await ap.approve();
        await vi.waitFor(() => expect(ap.state.sent).toBeNull());
        expect(events).toEqual(['applied']);
        expect(ap.state.open).toBe(false);
        expect(fake.approve).toHaveBeenCalledTimes(1);
    });

    it('reports an accepted approval as not yet applied until the operation shows approvedAt', async () => {
        const fake = install();
        fake.approve.mockResolvedValue({ status: 202, operation: op() });
        const ap = opened();
        const events: string[] = [];
        ap.on(e => events.push(e));
        ap.confirm(true);

        await ap.approve();
        expect(ap.state.open).toBe(false);
        expect(ap.state.sent).toMatchObject({ pointId: 'rp-1', status: 'accepted' });
        expect(events).toEqual(['accepted']);
        expect(ap.reviewBlock.value).toMatch(/Waiting for KFM to apply it/);

        ap.sync(op(), false);
        expect(ap.state.sent?.status).toBe('accepted');

        ap.sync(op({ emergencyRecovery: point({ approvedAt: '2026-12-06T12:02:00Z' }) }), false);
        expect(ap.state.sent).toBeNull();
        expect(events).toEqual(['accepted', 'applied']);
    });

    it('drops an accepted approval for a point that was replaced, with a notice', async () => {
        const fake = install();
        fake.approve.mockResolvedValue({ status: 202, operation: op() });
        const ap = opened();
        ap.confirm(true);
        await ap.approve();
        ap.sync(op({ revision: 'op-r3', emergencyRecovery: point({ id: 'rp-3' }) }), false);
        expect(ap.state.sent).toBeNull();
        expect(ap.state.notice?.title).toMatch(/changed/);
        expect(ap.reviewBlock.value).toBeNull();
    });

    it('blocks a second POST on a synchronous double click', async () => {
        const fake = install();
        let finish!: (v: unknown) => void;
        fake.approve.mockReturnValue(new Promise(r => (finish = r)));
        const ap = opened();
        ap.confirm(true);
        const first = ap.approve();
        expect(await ap.approve()).toBeNull();
        ap.close();
        expect(ap.state.open).toBe(true);
        finish({ status: 202, operation: op() });
        await first;
        expect(fake.approve).toHaveBeenCalledTimes(1);
    });
});
