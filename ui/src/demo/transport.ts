// LOCAL DEMO TRANSPORT. Present only in builds made with `--mode demo`; a normal build never imports it.
// It answers the same calls as the real transport with the same generated DTOs, from an in-memory simulation.
// No request is made to any server.
import { reactive } from 'vue';

import { ApiError } from '@/api/errors';
import type { ConsoleTransport, ReadOptions } from '@/api/transport';
import type { Action, Capability, Operation, OperationPage, Problem, ProblemCode, Role, Service, Session, Site, SiteObservation } from '@/api/types';

import { buildServices, iso, livePlan, SEC, type SimLive, type SimService } from './data';

/** Demo-only switches, driven by the demo banner. */
export const demoControls = reactive<{ signedIn: boolean; role: Role; outage: boolean }>({ signedIn: true, role: 'Operator', outage: false });

const LATENCY_MS = 220;
const QUEUE_MS = 2500;

let services: SimService[] = buildServices(Date.now());

export function resetDemo() {
    services = buildServices(Date.now());
    demoControls.signedIn = true;
    demoControls.role = 'Operator';
    demoControls.outage = false;
}

// ---------------------------------------------------------------- helpers

function problem(status: number, code: ProblemCode, title: string, detail?: string): ApiError {
    const body: Problem = { title, status, code, ...(detail ? { detail } : {}) };
    return new ApiError('http', title, status, body);
}

const unauthorized = () => problem(401, 'session-expired', 'Sign-in required');
const unavailable = () => problem(503, 'coordinator-unavailable', 'The authoritative state could not be read');

function delay(signal?: AbortSignal): Promise<void> {
    return new Promise((resolve, reject) => {
        if (signal?.aborted) return reject(new ApiError('aborted', 'The request was cancelled.'));
        const t = setTimeout(resolve, LATENCY_MS);
        signal?.addEventListener(
            'abort',
            () => {
                clearTimeout(t);
                reject(new ApiError('aborted', 'The request was cancelled.'));
            },
            { once: true }
        );
    });
}

/** Common front matter for a read: latency, abort, outage, session. */
async function begin(o?: ReadOptions) {
    await delay(o?.signal);
    if (demoControls.outage) throw unavailable();
    if (!demoControls.signedIn) throw unauthorized();
}

function find(namespace: string, name: string): SimService {
    const svc = services.find(s => s.namespace === namespace && s.name === name);
    if (!svc) throw problem(404, 'not-found', 'Not found');
    return svc;
}

// ---------------------------------------------------------------- simulation

interface Evaluated {
    state: Operation['state'];
    phase?: Operation['phase'];
    actions: Action[];
    startedAt?: number;
    completedAt?: number;
    finished: 'Succeeded' | 'Halted' | null;
}

/** Where a live operation is at `now`, computed from timestamps so it keeps moving across page navigations. */
function evaluate(op: SimLive, now: number): Evaluated {
    if (now < op.startAt) {
        return { state: 'Queued', actions: op.steps.map(s => ({ label: s.label, phase: s.phase, state: 'Pending' as const })), finished: null };
    }
    const t = now - op.startAt;
    let acc = 0;
    const actions: Action[] = [];
    let phase: Operation['phase'];
    let halted = false;
    for (let i = 0; i < op.steps.length; i++) {
        const s = op.steps[i]!;
        const start = acc;
        const end = acc + s.ms;
        acc = end;
        if (halted) {
            actions.push({ label: s.label, phase: s.phase, state: 'Pending' });
            continue;
        }
        const base = { label: s.label, phase: s.phase };
        if (t >= end) {
            if (op.haltAt === i) {
                actions.push({ ...base, state: 'Failed', summary: s.failSummary ?? 'The verification did not pass.', startedAt: iso(op.startAt + start), completedAt: iso(op.startAt + end) });
                phase = s.phase;
                halted = true;
            } else {
                actions.push({ ...base, state: 'Succeeded', summary: s.summary, startedAt: iso(op.startAt + start), completedAt: iso(op.startAt + end) });
                phase = s.phase;
            }
        } else if (t >= start) {
            actions.push({ ...base, state: 'Running', startedAt: iso(op.startAt + start) });
            phase = s.phase;
            halted = false;
            // everything after is pending
            for (let j = i + 1; j < op.steps.length; j++) actions.push({ label: op.steps[j]!.label, phase: op.steps[j]!.phase, state: 'Pending' });
            return { state: 'Running', phase, actions, startedAt: op.startAt, finished: null };
        } else {
            actions.push({ ...base, state: 'Pending' });
        }
    }
    if (halted) return { state: 'Halted', phase, actions, startedAt: op.startAt, finished: 'Halted' };
    return { state: 'Succeeded', phase, actions, startedAt: op.startAt, completedAt: op.startAt + acc, finished: 'Succeeded' };
}

function liveDto(op: SimLive, ev: Evaluated): Operation {
    return {
        id: op.id,
        mode: 'Planned',
        target: op.target,
        state: ev.state,
        ...(ev.phase ? { phase: ev.phase } : {}),
        requestedAt: iso(op.requestedAt),
        ...(ev.startedAt ? { startedAt: iso(ev.startedAt) } : {}),
        ...(ev.completedAt ? { completedAt: iso(ev.completedAt) } : {}),
        activeGenerationBefore: op.generationBefore,
        ...(ev.state === 'Succeeded' ? { activeGenerationAfter: op.generationBefore + 1 } : {}),
        actions: ev.actions
    };
}

/** Apply a finished live operation to the service (once) and bump the revision when anything material changed. */
function settle(svc: SimService, now: number) {
    if (svc.live) {
        const ev = evaluate(svc.live, now);
        if (ev.finished === 'Succeeded') {
            svc.history.unshift(liveDto(svc.live, ev));
            svc.activeSite = svc.live.target;
            svc.generation = svc.live.generationBefore + 1;
            svc.live = null;
        }
    }
    const ev = svc.live ? evaluate(svc.live, now) : null;
    const sig = `${svc.activeSite}|${svc.generation}|${svc.live?.id ?? ''}|${ev?.state ?? ''}|${ev?.phase ?? ''}|${svc.readiness.Primary}|${svc.readiness.Failover}`;
    if (sig !== svc.sig) {
        if (svc.sig !== '') svc.rev++;
        svc.sig = sig;
    }
}

function capabilities(svc: SimService, ev: Evaluated | null): Capability[] {
    return (['Failover', 'Primary'] as Site[]).map((target): Capability => {
        if (demoControls.role !== 'Operator') return { target, allowed: false, reason: 'ReadOnly' };
        if (ev) return { target, allowed: false, reason: 'Busy' };
        if (target === svc.activeSite) return { target, allowed: false, reason: 'AlreadyActive' };
        const r = svc.readiness[target];
        if (r === 'NotReady') return { target, allowed: false, reason: 'NotReady' };
        if (r === 'Unknown') return { target, allowed: false, reason: 'StateUnverified' };
        return { target, allowed: true };
    });
}

function serviceDto(svc: SimService, now: number): Service {
    settle(svc, now);
    const ev = svc.live ? evaluate(svc.live, now) : null;
    const sites: SiteObservation[] = (['Primary', 'Failover'] as Site[]).map(s => ({
        site: s,
        clusterId: svc.clusters[s],
        readiness: svc.readiness[s],
        ...(svc.readiness[s] === 'Unknown' ? {} : { observedAt: iso(now - (s === 'Primary' ? 4 : 9) * SEC) })
    }));
    return {
        namespace: svc.namespace,
        name: svc.name,
        label: svc.label,
        state: ev && (ev.state === 'Queued' || ev.state === 'Running' || ev.state === 'Halted') ? ev.state : 'Idle',
        activeSite: svc.activeSite,
        activeGeneration: svc.generation,
        publication: svc.publication,
        observedAt: iso(now),
        revision: `"${svc.name}-r${svc.rev}"`,
        ...(svc.live ? { operationId: svc.live.id, requestedSite: svc.live.target } : {}),
        sites,
        plannedTargets: capabilities(svc, ev)
    };
}

function operationsFor(svc: SimService, now: number): Operation[] {
    settle(svc, now);
    const live = svc.live ? [liveDto(svc.live, evaluate(svc.live, now))] : [];
    return [...live, ...svc.history];
}

// ---------------------------------------------------------------- transport

export const demoTransport: ConsoleTransport = {
    demo: true,

    async getSession(o) {
        await delay(o?.signal);
        if (demoControls.outage) throw unavailable();
        if (!demoControls.signedIn) throw unauthorized();
        const session: Session = { user: { displayName: 'Demo Operator', role: demoControls.role }, environment: 'Demo', coordinatorClusterId: 'zc-demo-trusted' };
        return session;
    },

    async startSignIn() {
        await delay();
        demoControls.signedIn = true;
    },

    async signOut() {
        await delay();
        if (!demoControls.signedIn) throw unauthorized();
        demoControls.signedIn = false;
    },

    async listServices(o) {
        await begin(o);
        const now = Date.now();
        return { services: services.map(s => serviceDto(s, now)), observedAt: iso(now) };
    },

    async getService(namespace, name, o) {
        await begin(o);
        return serviceDto(find(namespace, name), Date.now());
    },

    async listOperations(namespace, name, query, o) {
        await begin(o);
        const svc = find(namespace, name);
        const limit = query.limit ?? 25;
        if (!Number.isInteger(limit) || limit < 1 || limit > 100) throw problem(400, 'invalid-request', 'Invalid request', 'limit must be between 1 and 100.');
        const all = operationsFor(svc, Date.now());
        let from = 0;
        if (query.cursor !== undefined) {
            const afterId = query.cursor.startsWith('after:') ? query.cursor.slice(6) : '';
            const at = all.findIndex(op => op.id === afterId);
            if (at < 0) throw problem(400, 'invalid-request', 'Invalid request', 'The cursor is not valid.');
            from = at + 1;
        }
        const operations = all.slice(from, from + limit);
        const more = from + limit < all.length;
        const page: OperationPage = { operations, ...(more ? { nextCursor: `after:${operations[operations.length - 1]!.id}` } : {}) };
        return page;
    },

    async getOperation(namespace, name, operationId, o) {
        await begin(o);
        const op = operationsFor(find(namespace, name), Date.now()).find(x => x.id === operationId);
        if (!op) throw problem(404, 'not-found', 'Not found');
        return op;
    },

    async submitOperation(namespace, name, args, o) {
        await begin(o);
        if (demoControls.role !== 'Operator') throw problem(403, 'forbidden', 'Forbidden');
        const svc = find(namespace, name);
        const now = Date.now();
        const { requestId, target } = args.body;

        // The same ID and target reads back what is recorded; the same ID with another target conflicts.
        const existing = operationsFor(svc, now).find(op => op.id === requestId);
        if (existing) {
            if (existing.target !== target) throw problem(409, 'request-id-conflict', 'Request ID conflict');
            return { status: 200 as const, operation: existing };
        }

        if (!args.ifMatch) throw problem(428, 'confirmation-required', 'If-Match is required');

        // Demo scenario: another observer changes this service between review and confirmation, once.
        if (svc.quirk === 'stale-once' && !svc.quirkUsed) {
            svc.quirkUsed = true;
            svc.readiness.Failover = 'Ready';
            svc.rev++;
        }

        const current = serviceDto(svc, now);
        if (args.ifMatch !== current.revision) throw problem(412, 'stale-revision', 'The confirmed service revision has changed');
        if (svc.live) throw problem(409, 'busy', 'A pending operation prevents submission');
        const cap = current.plannedTargets.find(c => c.target === target);
        if (!cap?.allowed) throw problem(409, 'target-unavailable', 'The target is not eligible');

        const plan = livePlan(svc, target);
        svc.live = { id: requestId, target, requestedAt: now, startAt: now + QUEUE_MS, steps: plan.steps, haltAt: plan.haltAt, generationBefore: svc.generation };
        const operation = liveDto(svc.live, evaluate(svc.live, now));

        // Demo scenario: the request is recorded but the response never arrives, once.
        if (svc.quirk === 'lost-response-once' && !svc.quirkUsed) {
            svc.quirkUsed = true;
            throw new ApiError('network', 'The connection dropped before a response arrived.');
        }

        return {
            status: 202 as const,
            operation,
            location: `/api/v1/services/${namespace}/${name}/operations/${requestId}`
        };
    }
};
