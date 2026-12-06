import { beforeEach, describe, expect, it, vi } from 'vitest';

import { setTransportForTests } from '@/api';
import { ApiError } from '@/api/errors';
import type { ConsoleTransport } from '@/api/transport';
import type { Operation, Service } from '@/api/types';

import { auth } from './auth';
import { createSwitchover } from './switchover';

const NS = 'data';
const NAME = 'postgresql';

function service(over: Partial<Service> = {}): Service {
    return {
        namespace: NS,
        name: NAME,
        label: 'PostgreSQL',
        state: 'Idle',
        activeSite: 'Primary',
        activeGeneration: 14,
        publication: 'ExternalName',
        observedAt: '2026-12-06T12:00:00Z',
        revision: '"r1"',
        sites: [
            { site: 'Primary', readiness: 'Ready', clusterId: 'a' },
            { site: 'Failover', readiness: 'Ready', clusterId: 'b' }
        ],
        plannedTargets: [
            { target: 'Failover', allowed: true },
            { target: 'Primary', allowed: false, reason: 'AlreadyActive' }
        ],
        ...over
    };
}

const op = (id: string, over: Partial<Operation> = {}): Operation => ({ id, mode: 'Planned', target: 'Failover', state: 'Queued', requestedAt: '2026-12-06T12:00:01Z', actions: [], ...over });
const refusal = (status: number) => new ApiError('http', `status ${status}`, status);

interface Fake {
    submit: ReturnType<typeof vi.fn>;
    get: ReturnType<typeof vi.fn>;
}

function install(): Fake {
    const fake: Fake = { submit: vi.fn(), get: vi.fn() };
    setTransportForTests({
        demo: true,
        submitOperation: fake.submit,
        getOperation: fake.get
    } as unknown as ConsoleTransport);
    return fake;
}

function ready(sw = createSwitchover(NS, NAME), svc = service()) {
    sw.sync(svc, false);
    sw.open(svc, 'Failover');
    return sw;
}

beforeEach(() => {
    // Unresolved requests are persisted in sessionStorage; start every test without one.
    if (typeof sessionStorage !== 'undefined') sessionStorage.clear();
    auth.session = { user: { displayName: 'Op', role: 'Operator' }, environment: 'Staging', coordinatorClusterId: 'zc-stgfo-trusted' };
    auth.status = 'signed-in';
});

describe('planned switchover submission', () => {
    it('sends one conditional POST with the reviewed revision unchanged', async () => {
        const fake = install();
        fake.submit.mockImplementation(async (_ns: string, _n: string, args: { body: { requestId: string } }) => ({ status: 202, operation: op(args.body.requestId) }));
        const sw = ready();

        const result = await sw.submit();

        expect(fake.submit).toHaveBeenCalledTimes(1);
        const [ns, name, args] = fake.submit.mock.calls[0]!;
        expect([ns, name]).toEqual([NS, NAME]);
        expect(args.ifMatch).toBe('"r1"');
        expect(args.body).toMatchObject({ mode: 'Planned', target: 'Failover' });
        expect(args.body.requestId).toMatch(/^[0-9a-f-]{36}$/);
        expect(result?.id).toBe(args.body.requestId);
        expect(sw.state.intent).toBeNull();
        expect(sw.state.open).toBe(false);
    });

    it('blocks a second submission while the first is pending, even on a synchronous double click', async () => {
        const fake = install();
        let finish!: (v: unknown) => void;
        fake.submit.mockImplementation(
            (_ns: string, _n: string, args: { body: { requestId: string } }) => new Promise(r => (finish = () => r({ status: 202, operation: op(args.body.requestId) })))
        );
        const sw = ready();

        const first = sw.submit();
        const second = sw.submit(); // same tick: reactive state has not re-rendered yet
        expect(await second).toBeNull();
        expect(sw.state.step).toBe('submitting');
        expect(sw.locked.value).toBe(true);
        sw.close(); // cannot dismiss a request in flight
        expect(sw.state.open).toBe(true);

        finish(undefined);
        await first;
        expect(fake.submit).toHaveBeenCalledTimes(1);
    });

    it('handles 412 by requiring a refreshed review and a fresh confirmation, with a new request ID', async () => {
        const fake = install();
        fake.submit
            .mockRejectedValueOnce(refusal(412))
            .mockImplementation(async (_ns: string, _n: string, args: { body: { requestId: string } }) => ({ status: 202, operation: op(args.body.requestId) }));
        const sw = ready();

        expect(await sw.submit()).toBeNull();
        const firstId = fake.submit.mock.calls[0]![2].body.requestId;
        expect(sw.state.intent).toBeNull(); // a definitive refusal ends the intent
        expect(sw.state.step).toBe('review');
        expect(sw.state.changed).toBe(true);
        expect(sw.state.awaitingRefresh).toBe(true);
        expect(sw.state.refreshRequests).toBe(1);
        expect(sw.confirmBlock.value).not.toBeNull();

        // Nothing is re-sent on its own, and confirm stays unavailable until a newer read arrives AND is acknowledged.
        expect(fake.submit).toHaveBeenCalledTimes(1);
        expect(await sw.submit()).toBeNull();
        sw.sync(service({ revision: '"r2"' }), false);
        expect(sw.state.awaitingRefresh).toBe(false);
        expect(sw.state.snapshot?.revision).toBe('"r2"');
        expect(await sw.submit()).toBeNull(); // not yet acknowledged
        expect(fake.submit).toHaveBeenCalledTimes(1);

        sw.state.acknowledged = true;
        const operation = await sw.submit();
        const second = fake.submit.mock.calls[1]![2];
        expect(operation?.id).toBe(second.body.requestId);
        expect(second.ifMatch).toBe('"r2"');
        expect(second.body.requestId).not.toBe(firstId);
    });

    it('requires reconfirmation when the service changes while the dialog is open', () => {
        install();
        const sw = ready();
        expect(sw.confirmBlock.value).toBeNull();

        sw.sync(service({ revision: '"r2"' }), false);
        expect(sw.state.changed).toBe(true);
        expect(sw.state.snapshot?.revision).toBe('"r2"');
        expect(sw.confirmBlock.value).toMatch(/Review the updated details/);

        sw.state.acknowledged = true;
        expect(sw.confirmBlock.value).toBeNull();
    });

    it('treats an unreadable or unreachable response as unknown: keeps the same request ID, looks it up, never re-POSTs', async () => {
        const fake = install();
        fake.submit.mockRejectedValue(new ApiError('network', 'dropped'));
        fake.get.mockRejectedValueOnce(refusal(404));
        const sw = ready();

        expect(await sw.submit()).toBeNull();
        await vi.waitFor(() => expect(sw.state.lookup).toBe('not-found'));
        const id = fake.submit.mock.calls[0]![2].body.requestId;
        expect(sw.state.step).toBe('unknown');
        expect(sw.state.intent?.requestId).toBe(id);
        expect(fake.get).toHaveBeenCalledWith(NS, NAME, id);
        expect(sw.locked.value).toBe(true); // cannot start another while this is unresolved

        // The lookup finds it on the next explicit check.
        fake.get.mockResolvedValueOnce(op(id));
        const found = await sw.check();
        expect(found?.id).toBe(id);
        expect(sw.state.intent).toBeNull();
        expect(fake.submit).toHaveBeenCalledTimes(1); // the POST was never repeated
    });

    it('treats 503 as an unknown outcome, not a refusal', async () => {
        const fake = install();
        fake.submit.mockRejectedValue(refusal(503));
        fake.get.mockRejectedValue(refusal(503));
        const sw = ready();
        await sw.submit();
        await vi.waitFor(() => expect(sw.state.lookup).toBe('failed'));
        expect(sw.state.intent).not.toBeNull();
        expect(fake.submit).toHaveBeenCalledTimes(1);
    });

    it('ends the intent on a definitive refusal such as 409', async () => {
        const fake = install();
        fake.submit.mockRejectedValue(refusal(409));
        const sw = ready();
        await sw.submit();
        expect(sw.state.intent).toBeNull();
        expect(sw.state.error).not.toBeNull();
        expect(fake.get).not.toHaveBeenCalled();
    });

    it('resolves an unresolved request when it shows up in history', async () => {
        const fake = install();
        fake.submit.mockRejectedValue(new ApiError('network', 'dropped'));
        fake.get.mockRejectedValue(refusal(404));
        const sw = ready();
        await sw.submit();
        await vi.waitFor(() => expect(sw.state.lookup).toBe('not-found'));
        const id = sw.state.intent!.requestId;

        expect(sw.observe([op('someone-else')])).toBeNull();
        expect(sw.observe([op('someone-else'), op(id)])?.id).toBe(id);
        expect(sw.state.intent).toBeNull();
    });

    it('will not confirm while data is stale, for a read-only account, or when the target is no longer allowed', async () => {
        const fake = install();
        const sw = ready();

        sw.sync(service(), true);
        expect(sw.confirmBlock.value).toMatch(/stale/i);
        expect(await sw.submit()).toBeNull();

        sw.sync(service(), false);
        sw.sync(service({ plannedTargets: [{ target: 'Failover', allowed: false, reason: 'Busy' }] }), false);
        expect(sw.state.changed).toBe(false); // same revision: only the capability moved
        expect(sw.confirmBlock.value).toMatch(/no longer available/);

        sw.sync(service(), false);
        auth.session!.user.role = 'Viewer';
        expect(sw.confirmBlock.value).toMatch(/read-only/i);
        expect(await sw.submit()).toBeNull();
        expect(fake.submit).not.toHaveBeenCalled();
    });
});

describe('switchover modes', () => {
    const emergencyService = (over: Partial<Service> = {}) =>
        service({
            emergencyTargets: [
                { target: 'Failover', allowed: true },
                { target: 'Primary', allowed: false, reason: 'AlreadyActive' }
            ],
            ...over
        });

    it('keeps the simple planned flow for a planned-only profile: Planned is preselected', () => {
        install();
        const sw = ready();
        expect(sw.choices.value).toEqual(['Planned']);
        expect(sw.plannedOnly.value).toBe(true);
        expect(sw.state.mode).toBe('Planned');
        expect(sw.state.modeAuto).toBe(true);
        expect(sw.confirmBlock.value).toBeNull();
        sw.setMode('Emergency'); // not eligible: ignored
        expect(sw.state.mode).toBe('Planned');
    });

    it('offers only server-eligible modes and preselects nothing when Emergency is eligible', async () => {
        const fake = install();
        const sw = ready(createSwitchover(NS, NAME), emergencyService());
        expect(sw.choices.value).toEqual(['Planned', 'Emergency']);
        expect(sw.state.mode).toBeNull();
        expect(sw.confirmBlock.value).toMatch(/Choose planned or emergency/);
        expect(await sw.submit()).toBeNull();
        expect(fake.submit).not.toHaveBeenCalled();
    });

    it('offers Emergency alone when Planned is not eligible, still without preselecting it', () => {
        install();
        const svc = emergencyService({ plannedTargets: [{ target: 'Failover', allowed: false, reason: 'NotReady' }] });
        const sw = ready(createSwitchover(NS, NAME), svc);
        expect(sw.choices.value).toEqual(['Emergency']);
        expect(sw.state.mode).toBeNull();
        sw.setMode('Planned');
        expect(sw.state.mode).toBeNull();
        sw.setMode('Emergency');
        expect(sw.state.mode).toBe('Emergency');
    });

    it('carries the chosen Emergency mode in the request body and the retained intent', async () => {
        const fake = install();
        fake.submit.mockImplementation(async (_ns: string, _n: string, args: { body: { requestId: string } }) => ({
            status: 202,
            operation: op(args.body.requestId, { mode: 'Emergency' })
        }));
        const sw = ready(createSwitchover(NS, NAME), emergencyService());
        sw.setMode('Emergency');
        expect(sw.confirmBlock.value).toBeNull();

        const result = await sw.submit();
        expect(fake.submit).toHaveBeenCalledTimes(1);
        expect(fake.submit.mock.calls[0]![2].body).toMatchObject({ mode: 'Emergency', target: 'Failover' });
        expect(result?.mode).toBe('Emergency');
    });

    it('blocks confirmation when the chosen mode stops being eligible', () => {
        install();
        const sw = ready(createSwitchover(NS, NAME), emergencyService());
        sw.setMode('Emergency');
        sw.sync(emergencyService({ emergencyTargets: [{ target: 'Failover', allowed: false, reason: 'StateUnverified' }] }), false);
        expect(sw.state.mode).toBe('Emergency');
        expect(sw.confirmBlock.value).toMatch(/Emergency failover to this target is no longer available/);
    });

    it('drops an automatic Planned choice when Emergency becomes eligible, so the operator must choose', () => {
        install();
        const sw = ready();
        expect(sw.state.modeAuto).toBe(true);
        sw.sync(emergencyService(), false);
        expect(sw.state.mode).toBeNull();
        expect(sw.confirmBlock.value).toMatch(/Choose planned or emergency/);
    });

    it('never treats an operation with a different mode as this request: it keeps the ID and does not re-POST', async () => {
        const fake = install();
        const sw = ready(createSwitchover(NS, NAME), emergencyService());
        sw.setMode('Emergency');
        fake.submit.mockImplementation(async (_ns: string, _n: string, args: { body: { requestId: string } }) => ({
            status: 200,
            operation: op(args.body.requestId, { mode: 'Planned' })
        }));

        expect(await sw.submit()).toBeNull();
        expect(sw.state.step).toBe('unknown');
        expect(sw.state.intent?.mode).toBe('Emergency');
        expect(sw.state.lookup).toBe('failed');
        expect(sw.state.lookupError?.title).toMatch(/does not match/);
        expect(fake.get).not.toHaveBeenCalled();

        // A lookup that returns the same ID with another mode is not a match either.
        fake.get.mockResolvedValue(op(sw.state.intent!.requestId, { mode: 'Planned' }));
        expect(await sw.check()).toBeNull();
        expect(sw.state.intent).not.toBeNull();
        expect(sw.observe([op(sw.state.intent!.requestId, { mode: 'Planned' })])).toBeNull();
        expect(fake.submit).toHaveBeenCalledTimes(1);
    });

    it('uses a new request ID for every confirmation, so an ID is never reused for another mode', async () => {
        const fake = install();
        fake.submit.mockRejectedValueOnce(refusal(409)).mockResolvedValue({ status: 202, operation: op('p') });
        const sw = ready(createSwitchover(NS, NAME), emergencyService());
        sw.setMode('Emergency');
        await sw.submit();
        sw.setMode('Planned');
        fake.submit.mockImplementation(async (_ns: string, _n: string, args: { body: { requestId: string } }) => ({ status: 202, operation: op(args.body.requestId) }));
        await sw.submit();
        const [a, b] = fake.submit.mock.calls.map(c => c[2].body);
        expect(a).toMatchObject({ mode: 'Emergency' });
        expect(b).toMatchObject({ mode: 'Planned' });
        expect(a.requestId).not.toBe(b.requestId);
    });

    it('restores a saved intent without a mode as Planned', () => {
        const fake = install();
        fake.get.mockReturnValue(new Promise(() => {}));
        sessionStorage.setItem(`kfm:request:demo:${NS}/${NAME}`, JSON.stringify({ requestId: 'r', namespace: NS, name: NAME, target: 'Failover', revision: '"r1"', startedAt: 1 }));
        const sw = createSwitchover(NS, NAME);
        expect(sw.state.intent?.mode).toBe('Planned');
    });
});
