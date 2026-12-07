// LOCAL DEMO TRANSPORT. Present only in builds made with `--mode demo`; a normal build never imports it.
// It answers the same calls as the real transport with the same generated DTOs, from an in-memory simulation.
// No request is made to any server.
import { reactive } from 'vue';

import { ApiError } from '@/api/errors';
import type { ConsoleTransport, ReadOptions } from '@/api/transport';
import type {
    Action,
    Capability,
    Operation,
    OperationPage,
    Problem,
    ProblemCode,
    RecoveryPoint,
    Role,
    Service,
    Session,
    Site,
    SiteObservation
} from '@/api/types';

import { actionId, buildServices, emergencyPlan, iso, livePlan, recoveryPoint, SEC, type SimLive, type SimService, simJob, simJobLogs } from './data';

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

/**
 * Absolute start and end of every step. An Emergency operation's approval step never ends on its own: it ends
 * when the recorded point is approved, and every later step starts from then.
 */
function timeline(op: SimLive): { start: number; end: number }[] {
    let at = op.startAt;
    return op.steps.map((s, i) => {
        const start = at;
        const gate = op.recovery && op.recovery.gateAt === i;
        const end = gate ? (op.recovery!.approvedAt === null ? Number.POSITIVE_INFINITY : Math.max(start, op.recovery!.approvedAt)) : start + s.ms;
        at = end;
        return { start, end };
    });
}

/**
 * Where a live operation is at `now`, computed from timestamps so it keeps moving across page navigations. Every
 * action carries its stable ID, and a Job step that has started carries its Job with live pod and container state.
 */
function evaluate(op: SimLive, now: number): Evaluated {
    const ev = evaluateSteps(op, now);
    const tl = timeline(op);
    ev.actions = ev.actions.map((a, i) => {
        const job = simJob(op.steps[i]!, op.id, a.state, { ...tl[i]!, now }, true);
        return { id: actionId(i), ...a, ...(job ? { job } : {}) };
    });
    return ev;
}

function evaluateSteps(op: SimLive, now: number): Evaluated {
    if (now < op.startAt) {
        return { state: 'Queued', actions: op.steps.map(s => ({ label: s.label, phase: s.phase, state: 'Pending' as const })), finished: null };
    }
    const tl = timeline(op);
    const actions: Action[] = [];
    let phase: Operation['phase'];
    let halted = false;
    for (let i = 0; i < op.steps.length; i++) {
        const s = op.steps[i]!;
        const { start, end } = tl[i]!;
        if (halted) {
            actions.push({ label: s.label, phase: s.phase, state: 'Pending' });
            continue;
        }
        const base = { label: s.label, phase: s.phase };
        if (now >= end) {
            if (op.haltAt === i) {
                actions.push({ ...base, state: 'Failed', summary: s.failSummary ?? 'The verification did not pass.', startedAt: iso(start), completedAt: iso(end) });
                halted = true;
            } else {
                const summary = op.recovery?.gateAt === i ? `${s.summary} Point ${op.recovery.id} at ${op.recovery.position}.` : s.summary;
                actions.push({ ...base, state: 'Succeeded', summary, startedAt: iso(start), completedAt: iso(end) });
            }
            phase = s.phase;
        } else if (now >= start) {
            actions.push({ ...base, state: 'Running', startedAt: iso(start) });
            phase = s.phase;
            for (let j = i + 1; j < op.steps.length; j++) actions.push({ label: op.steps[j]!.label, phase: op.steps[j]!.phase, state: 'Pending' });
            return { state: 'Running', phase, actions, startedAt: op.startAt, finished: null };
        } else {
            actions.push({ ...base, state: 'Pending' });
        }
    }
    if (halted) return { state: 'Halted', phase, actions, startedAt: op.startAt, finished: 'Halted' };
    return { state: 'Succeeded', phase, actions, startedAt: op.startAt, completedAt: tl.at(-1)?.end ?? op.startAt, finished: 'Succeeded' };
}

/** The recorded point, once the approval step has started (the fence and the recording are done). */
function recordedPoint(op: SimLive, ev: Evaluated): RecoveryPoint | null {
    const rec = op.recovery;
    if (!rec || ev.state === 'Queued' || ev.actions[rec.gateAt]?.state === 'Pending') return null;
    return { id: rec.id, position: rec.position, possibleDataLoss: rec.possibleDataLoss, ...(rec.approvedAt !== null ? { approvedAt: iso(rec.approvedAt) } : {}) };
}

/** The operation revision: bumped whenever anything the operator could review changes. */
function operationRevision(op: SimLive, ev: Evaluated, point: RecoveryPoint | null): string {
    const sig = `${ev.state}|${ev.phase ?? ''}|${ev.actions.map(a => a.state).join(',')}|${point ? `${point.id}|${point.position}|${point.approvedAt ?? ''}` : ''}`;
    if (sig !== op.sig) {
        if (op.sig !== '') op.rev++;
        op.sig = sig;
    }
    return `"op-${op.id.slice(0, 8)}-r${op.rev}"`;
}

function liveDto(op: SimLive, ev: Evaluated): Operation {
    const point = recordedPoint(op, ev);
    return {
        id: op.id,
        mode: op.mode,
        target: op.target,
        state: ev.state,
        ...(ev.phase ? { phase: ev.phase } : {}),
        requestedAt: iso(op.requestedAt),
        ...(ev.startedAt ? { startedAt: iso(ev.startedAt) } : {}),
        ...(ev.completedAt ? { completedAt: iso(ev.completedAt) } : {}),
        activeGenerationBefore: op.generationBefore,
        ...(ev.state === 'Succeeded' ? { activeGenerationAfter: op.generationBefore + 1 } : {}),
        revision: operationRevision(op, ev, point),
        ...(point ? { emergencyRecovery: point } : {}),
        actions: ev.actions
    };
}

/** Apply a finished live operation to the service (once) and bump the revision when anything material changed. */
function settle(svc: SimService, now: number) {
    if (svc.live) {
        const ev = evaluate(svc.live, now);
        if (ev.finished === 'Succeeded') {
            // A finished operation no longer holds the slot, so it carries no revision.
            const done = liveDto(svc.live, ev);
            delete done.revision;
            // Pods are reported only for the live operation; a finished one keeps its Job name and Grafana link.
            done.actions = done.actions.map(a => (a.job ? { ...a, job: { name: a.job.name, ...(a.job.grafanaLogsUrl ? { grafanaLogsUrl: a.job.grafanaLogsUrl } : {}) } } : a));
            svc.history.unshift(done);
            svc.activeSite = svc.live.target;
            svc.generation = svc.live.generationBefore + 1;
            // The pre-actions scaled a standby target up, so its endpoints are now observed ready.
            if (svc.readiness[svc.live.target] === 'Standby') {
                svc.readiness[svc.live.target] = 'Ready';
                delete svc.readinessMessage[svc.live.target];
            }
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

const SITES: Site[] = ['Failover', 'Primary'];

/** Checks shared by both modes, in the order the server applies them. */
function commonBlock(svc: SimService, ev: Evaluated | null, target: Site): Capability['reason'] | null {
    if (demoControls.role !== 'Operator') return 'ReadOnly';
    if (ev) return 'Busy';
    if (target === svc.activeSite) return 'AlreadyActive';
    const r = svc.readiness[target];
    if (r === 'NotReady') return 'NotReady';
    if (r === 'Unknown') return 'StateUnverified';
    return null;
}

function plannedCapabilities(svc: SimService, ev: Evaluated | null): Capability[] {
    return SITES.map((target): Capability => {
        const reason = commonBlock(svc, ev, target);
        return reason ? { target, allowed: false, reason } : { target, allowed: true };
    });
}

/** Only configured emergency targets are reported. Invalid Jobs or publishing make them unavailable. */
function emergencyCapabilities(svc: SimService, ev: Evaluated | null): Capability[] {
    const cfg = svc.emergency;
    if (!cfg) return [];
    return SITES.filter(t => cfg.targets.includes(t)).map((target): Capability => {
        if (demoControls.role !== 'Operator') return { target, allowed: false, reason: 'ReadOnly' };
        if (!cfg.valid) return { target, allowed: false, reason: 'ConfigurationInvalid' };
        const reason = commonBlock(svc, ev, target);
        return reason ? { target, allowed: false, reason } : { target, allowed: true };
    });
}

function serviceDto(svc: SimService, now: number): Service {
    settle(svc, now);
    const ev = svc.live ? evaluate(svc.live, now) : null;
    const sites: SiteObservation[] = (['Primary', 'Failover'] as Site[]).map(s => ({
        site: s,
        clusterId: svc.clusters[s],
        readiness: svc.readiness[s],
        ...(svc.readinessMessage[s] ? { message: svc.readinessMessage[s] } : {}),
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
        plannedTargets: plannedCapabilities(svc, ev),
        // Planned-only profiles omit the list entirely.
        ...(svc.emergency ? { emergencyTargets: emergencyCapabilities(svc, ev) } : {})
    };
}

/** A minimal, illustrative FailoverService configuration without runtime state. The live adapter returns the real one. */
function demoManifest(svc: SimService, now: number): string {
    settle(svc, now);
    return [
        '# Demo data: an illustrative manifest, not read from a cluster.',
        'apiVersion: kfm.zyno.io/v1alpha1',
        'kind: FailoverService',
        'metadata:',
        `  name: ${svc.name}`,
        `  namespace: ${svc.namespace}`,
        'spec:',
        `  serviceName: ${svc.name}`,
        `  failoverActive: ${svc.activeSite === 'Failover'}`,
        '  primaryCluster:',
        `    primaryModeAddress: ${svc.name}.${svc.namespace}.svc.cluster.local`,
        '    failoverModeAddress: 192.0.2.20',
        '  failoverCluster:',
        '    primaryModeAddress: 192.0.2.10',
        `    failoverModeAddress: ${svc.name}.${svc.namespace}.svc.cluster.local`,
        ''
    ].join('\n');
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

    async getServiceYaml(namespace, name, o) {
        await begin(o);
        // Like the live adapter: Operators only.
        if (demoControls.role !== 'Operator') throw problem(403, 'forbidden', 'Forbidden', 'Operator access is required to view service YAML');
        return { yaml: demoManifest(find(namespace, name), Date.now()) };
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
        // Like the server, a list reports only each Job's name; pods and the Grafana link come from getOperation.
        const operations = all.slice(from, from + limit).map(op => ({ ...op, actions: op.actions.map(a => (a.job ? { ...a, job: { name: a.job.name } } : a)) }));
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

    async readActionLogs(namespace, name, operationId, wantedAction, target, o) {
        await begin(o);
        // Like the live adapter: Operators only, the live operation only, and only a pod and container of that action's Job.
        if (demoControls.role !== 'Operator') throw problem(403, 'forbidden', 'Forbidden', 'Operator access is required for container logs');
        const svc = find(namespace, name);
        const now = Date.now();
        settle(svc, now);
        const live = svc.live;
        if (!live || live.id !== operationId) throw problem(404, 'not-found', 'Not found', 'Active operation not found');
        const ev = evaluate(live, now);
        const i = ev.actions.findIndex(a => a.id === wantedAction);
        const action = ev.actions[i];
        if (!action?.job) throw problem(404, 'not-found', 'Not found', 'Action Job not found');
        const pod = action.job.pods?.find(p => p.name === target.pod);
        const container = pod?.containers.find(c => c.name === target.container);
        if (!container) throw problem(404, 'not-found', 'Not found', 'Action container not found');
        if (container.state === 'Waiting' && container.restartCount === 0) throw problem(409, 'logs-unavailable', 'Container logs are not available yet');
        return { text: simJobLogs(live.steps[i]!, action.state === 'Failed', { ...timeline(live)[i]!, now }) };
    },

    async submitOperation(namespace, name, args, o) {
        await begin(o);
        if (demoControls.role !== 'Operator') throw problem(403, 'forbidden', 'Forbidden');
        const svc = find(namespace, name);
        const now = Date.now();
        const { requestId, target, mode } = args.body;
        if (mode !== 'Planned' && mode !== 'Emergency') throw problem(400, 'invalid-request', 'Invalid request', 'mode must be Planned or Emergency.');

        // The same ID, target and mode reads back what is recorded; the same ID with another target or mode conflicts.
        const existing = operationsFor(svc, now).find(op => op.id === requestId);
        if (existing) {
            if (existing.target !== target || existing.mode !== mode) throw problem(409, 'request-id-conflict', 'Request ID conflict');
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
        // The server derives the allowed target and mode again here; the console's earlier read is not trusted.
        const caps = mode === 'Planned' ? current.plannedTargets : (current.emergencyTargets ?? []);
        const cap = caps.find(c => c.target === target);
        if (!cap?.allowed) throw problem(409, 'target-unavailable', 'The target is not eligible in this mode');

        if (mode === 'Emergency') {
            const plan = emergencyPlan(svc.key, requestId, target);
            if (!plan) throw problem(409, 'target-unavailable', 'The target is not eligible in this mode');
            svc.live = { id: requestId, mode, target, requestedAt: now, startAt: now + QUEUE_MS, steps: plan.steps, recovery: plan.recovery, generationBefore: svc.generation, rev: 1, sig: '' };
        } else {
            const plan = livePlan(svc, target);
            svc.live = { id: requestId, mode, target, requestedAt: now, startAt: now + QUEUE_MS, steps: plan.steps, haltAt: plan.haltAt, generationBefore: svc.generation, rev: 1, sig: '' };
        }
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
    },

    async approveRecoveryPoint(namespace, name, operationId, args, o) {
        await begin(o);
        // Operator only, like every mutation. A real adapter also refuses cross-origin requests here.
        if (demoControls.role !== 'Operator') throw problem(403, 'forbidden', 'Forbidden');
        const svc = find(namespace, name);
        const pointId = args.body.recoveryPointId;
        if (typeof pointId !== 'string' || !pointId.trim()) throw problem(400, 'invalid-request', 'Invalid request', 'recoveryPointId is required.');
        const now = Date.now();
        settle(svc, now);

        const live = svc.live;
        if (!live || live.id !== operationId) {
            if (svc.history.some(op => op.id === operationId)) throw problem(409, 'not-awaiting-approval', 'The operation is not waiting for approval');
            throw problem(404, 'not-found', 'Not found');
        }
        const rec = live.recovery;
        if (live.mode !== 'Emergency' || !rec || !recordedPoint(live, evaluate(live, now))) {
            throw problem(409, 'not-awaiting-approval', 'The operation is not waiting for approval');
        }

        // Idempotent: the same point, already approved, reads back. Any other point is a mismatch.
        if (rec.approvedAt !== null) {
            if (rec.id !== pointId) throw problem(409, 'recovery-point-mismatch', 'The recovery point does not match');
            return { status: 200 as const, operation: liveDto(live, evaluate(live, now)) };
        }

        if (!args.ifMatch) throw problem(428, 'confirmation-required', 'If-Match is required');

        // Demo scenario: the coordinator re-recorded the point once (the replica replayed more WAL), so the reviewed
        // evidence is stale.
        if (svc.quirk === 'point-moves-once' && !svc.quirkUsed) {
            svc.quirkUsed = true;
            Object.assign(rec, recoveryPoint(live.id, 2));
        }

        const current = liveDto(live, evaluate(live, now));
        if (args.ifMatch !== current.revision) throw problem(412, 'stale-revision', 'The reviewed operation revision has changed');
        if (pointId !== rec.id) throw problem(409, 'recovery-point-mismatch', 'The recovery point does not match');

        rec.approvedAt = now;
        return { status: 202 as const, operation: liveDto(live, evaluate(live, now)) };
    }
};
