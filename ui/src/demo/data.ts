// LOCAL DEMO DATA. Invented services and results, used only by builds made with `--mode demo`.
// Nothing here represents real infrastructure, and a normal build never contains this file.
import type { Action, ActionContainer, ActionJob, Operation, OperationMode, Phase, Publication, Readiness, RequestMode, Site } from '@/api/types';

/** A Kubernetes Job a step runs, as the demo simulates it. */
export interface SimJob {
    /** Job name prefix; the operation's short ID is appended. */
    name: string;
    container: string;
    image: string;
    /** Output lines, printed evenly while the container runs. */
    logs: string[];
    /** Output lines instead of `logs` when this step is the one that fails. */
    failLogs?: string[];
    /** The first image pulls fail and back off before the registry serves the image. */
    slowPull?: boolean;
}

export interface SimStep {
    phase: Phase;
    label: string;
    summary: string;
    /** Result text if this step is the one that halts the operation. */
    failSummary?: string;
    ms: number;
    /** Present when the step runs a Job, so the console can show its pod and container state. */
    job?: SimJob;
}

/**
 * - stale-once: the first planned confirmation is refused as stale.
 * - lost-response-once: the first planned submission is recorded but its response is lost.
 * - halt-at-verify: planned switchovers halt at the last verification.
 * - point-moves-once: the first recovery-point approval finds the point re-recorded, so the reviewed evidence is stale.
 */
export type Quirk = 'stale-once' | 'lost-response-once' | 'halt-at-verify' | 'point-moves-once';

/** The recorded recovery point of a simulated Emergency operation and the step that waits for its approval. */
export interface SimRecovery {
    /** Index of the step that waits for approval. The point is recorded once that step starts. */
    gateAt: number;
    id: string;
    position: string;
    possibleDataLoss: string;
    approvedAt: number | null;
}

export interface SimLive {
    id: string;
    mode: RequestMode;
    target: Site;
    requestedAt: number;
    startAt: number;
    steps: SimStep[];
    /** Index of the step whose verification fails and halts the operation. */
    haltAt?: number;
    generationBefore: number;
    recovery?: SimRecovery;
    /** Operation revision counter and the signature it was last bumped for. */
    rev: number;
    sig: string;
}

/** Emergency configuration of a simulated profile: its `spec.emergency.targets` and whether its Jobs and publishing are valid. */
export interface SimEmergency {
    targets: Site[];
    valid: boolean;
}

export interface SimService {
    /** Plan key: which simulated system this profile drives. */
    key: string;
    namespace: string;
    name: string;
    label: string;
    publication: Publication;
    clusters: Record<Site, string>;
    readiness: Record<Site, Readiness>;
    /** Optional observation message per site, as the coordinator reports it. */
    readinessMessage: Partial<Record<Site, string>>;
    activeSite: Site;
    generation: number;
    history: Operation[];
    live: SimLive | null;
    quirk?: Quirk;
    quirkUsed: boolean;
    /** Revision counter and the signature it was last bumped for. */
    rev: number;
    sig: string;
    /** Plan for a planned switchover to `target`. */
    plan(target: Site): SimStep[];
    /** Absent for planned-only profiles. */
    emergency?: SimEmergency;
}

const SEC = 1000;
const MIN = 60 * SEC;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

const site = (s: Site) => (s === 'Primary' ? 'Primary' : 'Failover');

type Row = [Phase, string, string, number?, SimJob?];
const PRE: Phase = 'ExecutingPreActions';
const RES: Phase = 'UpdatingResources';
const POST: Phase = 'ExecutingPostActions';

const steps = (rows: Row[]): SimStep[] => rows.map(([phase, label, summary, ms, job]) => ({ phase, label, summary, ms: ms ?? 2600, ...(job ? { job } : {}) }));

// Invented images on a reserved, unresolvable domain.
const IMAGE = (name: string) => `registry.demo.invalid/kfm/${name}`;

const JOBS = {
    pgFence: {
        name: 'pg-fence-drain',
        container: 'fence',
        image: IMAGE('pg-tools:16.4'),
        logs: [
            'Closing pooled client admission on pgbouncer.',
            'Pooled admission closed. 37 client connections drained.',
            'Closing direct client admission.',
            'Direct admission closed. 4 client connections drained.',
            'Waiting for the replica to replay the final WAL position.',
            'Replica replayed 0/5D3A9F8. Fence complete.'
        ]
    },
    pgVerify: {
        name: 'pg-verify-writes',
        container: 'verify',
        image: IMAGE('pg-tools:16.4'),
        logs: ['Writing test marker kfm-canary-7f3a.', 'Marker committed on the new writer.', 'Waiting for reverse replay on the former writer.', 'Marker replayed on the former writer. Verification passed.']
    },
    pgRecord: {
        name: 'pg-record-point',
        container: 'record',
        image: IMAGE('pg-tools:16.4'),
        logs: ['Reading pg_last_wal_replay_lsn() on the replica.', 'Last durable replay position: 0/5D3A9F8.', 'Recovery point recorded.']
    },
    pxcQuorum: {
        name: 'pxc-verify-quorum',
        container: 'quorum-check',
        image: IMAGE('pxc-tools:8.0'),
        logs: ['Checking Galera quorum on the target cluster.', 'wsrep_cluster_status=Primary wsrep_cluster_size=3', 'Quorum holds. Verification passed.'],
        failLogs: [
            'Checking Galera quorum on the target cluster.',
            'wsrep_cluster_status=non-Primary wsrep_cluster_size=2 (want 3)',
            'Waiting for quorum, 60 s left.',
            'wsrep_cluster_status=non-Primary wsrep_cluster_size=2 (want 3)',
            'Waiting for quorum, 30 s left.',
            'ERROR: quorum was not reached within 90 s.'
        ]
    },
    natsRestore: {
        name: 'nats-restore-snapshot',
        container: 'restore',
        image: IMAGE('nats-restore:2.10'),
        slowPull: true,
        logs: [
            'Fetching snapshot js-snap-2026-12-06T11:58Z.',
            'Restoring stream ORDERS (1.2 GiB).',
            'Restoring stream EVENTS (340 MiB).',
            'Restoring 5 durable consumers.',
            'Restored positions match the snapshot manifest.'
        ]
    }
} satisfies Record<string, SimJob>;

const PLANS: Record<string, (t: Site) => SimStep[]> = {
    postgresql: t =>
        steps([
            [PRE, 'Check replication lag', 'The standby is 0.4 s behind the writer.'],
            [PRE, 'Fence and drain the current writer', 'Pooled and direct client paths are closed. The replica replayed the final WAL position.', undefined, JOBS.pgFence],
            [PRE, `Promote the ${site(t)} writer`, 'CloudNativePG switched timelines using the former writer’s demotion token.'],
            [RES, 'Publish both PostgreSQL aliases', `The pooled and direct aliases now select the ${site(t)} site.`],
            [POST, 'Verify writes and reverse replay', 'A committed test marker replayed on the former writer.', undefined, JOBS.pgVerify],
            [POST, 'Verify admission gates reopen', 'Client admission is open on the new site.']
        ]),
    pxc: t =>
        steps([
            [PRE, 'Check cluster sync state', 'All nodes report Synced.'],
            [PRE, 'Fence, drain and promote PXC', 'Application connections settled and the target reached the final GTID before promotion.'],
            [RES, `Publish the ${site(t)} endpoint`, `ExternalName now points at the ${site(t)} site.`],
            [POST, 'Verify cluster quorum', `Quorum holds on the ${site(t)} cluster.`, undefined, JOBS.pxcQuorum],
            [POST, 'Verify admission gates reopen', 'Client admission is open on the new site.']
        ]),
    redis: t =>
        steps([
            [PRE, 'Wait for the replication offset', 'The replica caught up to the primary offset.'],
            [PRE, `Fence the old writer and promote the ${site(t)} replica`, 'The new writer reached the handoff marker before promotion.'],
            [RES, `Publish the ${site(t)} Sentinel alias`, 'The client alias selects Sentinel at the active site.'],
            [POST, 'Verify writer discovery and replication', 'Sentinel reports the new writer and the former writer resumed as a replica.']
        ]),
    jetstream: t =>
        steps([
            [PRE, 'Settle publish and acknowledgment work', 'Final stream and durable consumer positions are recorded.'],
            // Long enough to watch the image pull fail, back off and then succeed.
            [PRE, `Restore the snapshot at the ${site(t)} site`, 'Restored stream and consumer positions agree with the snapshot.', 12_000, JOBS.natsRestore],
            [RES, `Publish the ${site(t)} NATS alias`, 'The alias selects the restored JetStream domain.'],
            [POST, 'Verify publish, consume and acknowledge', 'The canary completed a round trip and the relay reconnected.']
        ]),
    sipbridge: t =>
        steps([
            [PRE, `Ready the ${site(t)} SIP pools`, 'Registration and interconnect pools are ready and Nexus is connected.'],
            [PRE, 'Update public SIP DNS', `New connections select the ${site(t)} site. Existing connections remain up for drain.`],
            [POST, 'Verify public SIP DNS', 'Registration and interconnect records resolve to the selected site.']
        ]),
    rtpbridge: t =>
        steps([
            [PRE, `Ready RTPbridge at the ${site(t)} site`, 'A media relay is ready and its control endpoint is published.'],
            [RES, 'Publish the active RTP alias', `New media allocations resolve to the ${site(t)} site. Existing sessions keep their original relay.`],
            [POST, 'Verify RTPbridge discovery', 'The active alias resolves to the intended ready media pool.']
        ])
};

/** Emergency plans. The step at EMERGENCY_GATE waits until an operator approves the recorded recovery point. */
const EMERGENCY_PLANS: Record<string, (t: Site) => SimStep[]> = {
    postgresql: t =>
        steps([
            [PRE, `Fence the ${site(t === 'Primary' ? 'Failover' : 'Primary')} writer`, 'The former writer is fenced. Pooled and direct client paths are closed.'],
            [PRE, 'Record the recovery point', `The ${site(t)} replica reported its last durable WAL position.`, undefined, JOBS.pgRecord],
            [PRE, 'Wait for recovery-point approval', 'An operator approved the exact recorded recovery point.'],
            [PRE, 'Recheck the fence', 'The former writer is still fenced.'],
            [PRE, `Promote the ${site(t)} writer at the recovery point`, 'CloudNativePG promoted the replica at the approved position.'],
            [RES, 'Publish both PostgreSQL aliases', `The pooled and direct aliases now select the ${site(t)} site.`],
            [POST, 'Verify writes on the new writer', `A committed test marker is readable on the ${site(t)} writer.`, undefined, JOBS.pgVerify]
        ])
};
const EMERGENCY_GATE = 2;

/** The step list of an Emergency operation and its pending recovery point, for a profile with an emergency plan. */
export function emergencyPlan(key: string, id: string, target: Site): { steps: SimStep[]; recovery: SimRecovery } | null {
    const plan = EMERGENCY_PLANS[key];
    if (!plan) return null;
    return { steps: plan(target), recovery: { gateAt: EMERGENCY_GATE, ...recoveryPoint(id, 1), approvedAt: null } };
}

/** The n-th recovery point recorded for an operation. Positions are invented WAL locations. */
export function recoveryPoint(operationId: string, n: number): { id: string; position: string; possibleDataLoss: string } {
    const positions = ['0/5D3A9F8', '0/5D3B120', '0/5D3C4E0'];
    return {
        id: `rp-${operationId.slice(0, 8)}-${n}`,
        position: positions[(n - 1) % positions.length]!,
        possibleDataLoss: 'Writes the fenced source acknowledged after this position may be lost.'
    };
}

/** Deterministic v4-shaped UUID from a seed, so demo history IDs are stable. */
export function uuidFrom(seed: string): string {
    let h = 2166136261;
    for (let i = 0; i < seed.length; i++) h = Math.imul(h ^ seed.charCodeAt(i), 16777619);
    const next = () => {
        h = (h + 0x6d2b79f5) | 0;
        let t = Math.imul(h ^ (h >>> 15), 1 | h);
        t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
        return ((t ^ (t >>> 14)) >>> 0).toString(16).padStart(8, '0');
    };
    const hex = next() + next() + next() + next();
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-4${hex.slice(13, 16)}-${'89ab'[parseInt(hex[16]!, 16) % 4]}${hex.slice(17, 20)}-${hex.slice(20, 32)}`;
}

const iso = (ms: number) => new Date(ms).toISOString();

// ---------------------------------------------------------------- simulated Jobs

/** The stable action address within an operation. */
export const actionId = (index: number) => `step-${index}`;

/** Waiting reasons a Job's container shows before it runs, each until the given fraction of the step. */
const NORMAL_START: [string, number][] = [['ContainerCreating', 0.3]];
const SLOW_PULL_START: [string, number][] = [
    ['ContainerCreating', 0.12],
    ['ErrImagePull', 0.3],
    ['ImagePullBackOff', 0.55]
];
const startStages = (job: SimJob) => (job.slowPull ? SLOW_PULL_START : NORMAL_START);

const jobName = (job: SimJob, operationId: string) => `${job.name}-${operationId.slice(0, 8)}`;
const podName = (job: string) => `${job}-${uuidFrom(job).slice(0, 5)}`;

/** An invented Grafana Explore link scoped to the Job and its time window. The demo never opens it. */
function grafanaUrl(job: string, from: number, to: number): string {
    const left = { datasource: 'loki', queries: [{ refId: 'A', expr: `{job_name="${job}"}` }], range: { from: String(from - MIN), to: String(to + MIN) } };
    return `https://grafana.demo.invalid/explore?left=${encodeURIComponent(JSON.stringify(left))}`;
}

/** What the console reports for a step's Job. Pods are listed only while the operation is live, as the server does. */
export function simJob(step: SimStep, operationId: string, state: Action['state'], t: { start: number; end: number; now: number }, withPods: boolean): ActionJob | undefined {
    const job = step.job;
    if (!job || state === 'Pending' || state === 'Skipped') return undefined;
    const name = jobName(job, operationId);
    const view: ActionJob = { name, grafanaLogsUrl: grafanaUrl(name, t.start, Math.min(t.end, t.now)) };
    if (!withPods) return view;
    const base = { name: job.container, image: job.image, restartCount: 0 };
    let phase: string;
    let container: ActionContainer;
    if (state === 'Running') {
        const f = Number.isFinite(t.end) && t.end > t.start ? (t.now - t.start) / (t.end - t.start) : 1;
        const waiting = startStages(job).find(([, until]) => f < until)?.[0];
        phase = waiting ? 'Pending' : 'Running';
        container = waiting ? { ...base, state: 'Waiting', reason: waiting, ready: false } : { ...base, state: 'Running', ready: true };
    } else if (state === 'Succeeded') {
        phase = 'Succeeded';
        container = { ...base, state: 'Terminated', reason: 'Completed', ready: false };
    } else {
        phase = 'Failed';
        container = { ...base, state: 'Terminated', reason: 'Error', ready: false };
    }
    return { ...view, pods: [{ name: podName(name), phase, containers: [container] }] };
}

/** The container's output so far, timestamped like the server's log reads: lines appear evenly once it is running. */
export function simJobLogs(step: SimStep, failed: boolean, t: { start: number; end: number; now: number }): string {
    const job = step.job;
    if (!job) return '';
    const lines = failed && job.failLogs ? job.failLogs : job.logs;
    const from = t.start + startStages(job).at(-1)![1] * (t.end - t.start);
    if (t.now < from) return '';
    const span = Math.max(1, t.end - from);
    const shown = t.now >= t.end ? lines.length : Math.min(lines.length, 1 + Math.floor(((t.now - from) / span) * lines.length));
    return lines
        .slice(0, shown)
        .map((line, k) => `${iso(from + Math.round((k / lines.length) * span))} ${line}\n`)
        .join('');
}

/** A finished operation, with action timestamps laid end to end from `start`. */
function finishedOperation(
    id: string,
    mode: OperationMode,
    target: Site,
    state: Operation['state'],
    requestedAt: number,
    plan: SimStep[],
    gens: { before: number; after: number },
    failAt?: number,
    /** Older records predate action IDs and Job details; only newer ones carry them. */
    observable = true
): Operation {
    const startedAt = requestedAt + 2 * SEC;
    let t = startedAt;
    const actions: Action[] = [];
    let phase: Phase | undefined;
    for (let i = 0; i < plan.length; i++) {
        const s = plan[i]!;
        const ident = observable ? { id: actionId(i) } : {};
        if (failAt !== undefined && i > failAt) {
            actions.push({ ...ident, label: s.label, phase: s.phase, state: 'Pending' });
            continue;
        }
        const failed = failAt === i;
        const state = failed ? 'Failed' : 'Succeeded';
        // A finished operation's Job pods are gone; only the Grafana link to its history remains.
        const job = observable ? simJob(s, id, state, { start: t, end: t + s.ms, now: t + s.ms }, false) : undefined;
        actions.push({
            ...ident,
            label: s.label,
            phase: s.phase,
            state,
            summary: failed ? (s.failSummary ?? 'The check did not pass.') : s.summary,
            startedAt: iso(t),
            completedAt: iso(t + s.ms),
            ...(job ? { job } : {})
        });
        t += s.ms;
        phase = s.phase;
    }
    return {
        id,
        mode,
        target,
        state,
        phase,
        requestedAt: iso(requestedAt),
        startedAt: iso(startedAt),
        completedAt: iso(t),
        activeGenerationBefore: gens.before,
        activeGenerationAfter: gens.after,
        actions
    };
}

const failSummaryFor = (key: string) =>
    key === 'jetstream' ? '2 of 5 durable consumers have not resumed.' : key === 'pxc' ? 'Quorum was not reached on the Failover cluster within 90 s.' : 'The verification did not pass.';

/** Past operations for a service, newest first, ending in the given verified state. */
function buildHistory(key: string, namespace: string, name: string, count: number, finalSite: Site, finalGen: number, now: number, spanMs: number, plan: (t: Site) => SimStep[]): Operation[] {
    // Outcome pattern: mostly clean switchovers, an occasional failed drill and legacy request.
    const outcomes = Array.from({ length: count }, (_, i) => (count > 8 && i % 7 === 4 ? 'fail' : count > 8 && i % 11 === 9 ? 'legacy' : 'ok'));
    const successes = outcomes.filter(o => o !== 'fail').length;
    let site: Site = successes % 2 === 0 ? finalSite : finalSite === 'Primary' ? 'Failover' : 'Primary';
    let gen = finalGen - successes;
    const ops: Operation[] = [];
    for (let i = 0; i < count; i++) {
        const target: Site = site === 'Primary' ? 'Failover' : 'Primary';
        const requestedAt = now - spanMs + Math.round((i / count) * spanMs) + ((i * 7919) % (3 * HOUR));
        const id = uuidFrom(`${namespace}/${name}/${i}`);
        const p = plan(target);
        // The older half of the history was recorded before actions carried IDs and Job details.
        const observable = i >= count / 2;
        if (outcomes[i] === 'fail') {
            const failAt = p.length - 2;
            p[failAt] = { ...p[failAt]!, failSummary: failSummaryFor(key) };
            ops.push(finishedOperation(id, 'Planned', target, 'Failed', requestedAt, p, { before: gen, after: gen }, failAt, observable));
            continue; // the verified site does not move
        }
        const mode: OperationMode = outcomes[i] === 'legacy' ? 'Legacy' : 'Planned';
        ops.push(finishedOperation(id, mode, target, 'Succeeded', requestedAt, p, { before: gen, after: gen + 1 }, undefined, observable));
        site = target;
        gen++;
    }
    return ops.reverse();
}

export function buildServices(now: number): SimService[] {
    const mk = (
        key: string,
        namespace: string,
        name: string,
        label: string,
        publication: Publication,
        activeSite: Site,
        generation: number,
        readiness: Record<Site, Readiness>,
        historyCount: number,
        quirk?: Quirk,
        emergency?: SimEmergency
    ): SimService => ({
        key,
        namespace,
        name,
        label,
        publication,
        clusters: { Primary: 'zc-stg-primary', Failover: 'zc-stg-failover' },
        readiness: { ...readiness },
        readinessMessage: {},
        activeSite,
        generation,
        history: buildHistory(key, namespace, name, historyCount, activeSite, generation, now, historyCount > 8 ? 40 * DAY : 14 * DAY, PLANS[key]!),
        live: null,
        quirk,
        quirkUsed: false,
        rev: 1,
        sig: '',
        plan: t => PLANS[key]!(t),
        ...(emergency ? { emergency: { targets: [...emergency.targets], valid: emergency.valid } } : {})
    });

    const ready: Record<Site, Readiness> = { Primary: 'Ready', Failover: 'Ready' };
    // PostgreSQL offers Emergency in the failover direction; the first approval finds its recovery point re-recorded.
    const postgres = mk('postgresql', 'data', 'postgresql', 'PostgreSQL', 'ExternalName', 'Primary', 14, ready, 34, 'point-moves-once', { targets: ['Failover'], valid: true });
    const pxc = mk('pxc', 'data', 'pxc', 'PXC', 'ExternalName', 'Primary', 7, { Primary: 'Ready', Failover: 'NotReady' }, 5);
    pxc.readinessMessage.Failover = 'No ready endpoints observed.';
    // Redis lists an emergency target whose Jobs are not valid, so the server reports Emergency as unavailable.
    // Its Primary site is intentionally scaled down while Failover serves, so it is observed as Standby.
    const redis = mk('redis', 'cache', 'redis', 'Redis', 'ExternalName', 'Failover', 9, { Primary: 'Standby', Failover: 'Ready' }, 4, undefined, {
        targets: ['Primary'],
        valid: false
    });
    redis.readinessMessage.Primary = 'StatefulSet redis is intentionally scaled to 0 replicas.';
    const jetstream = mk('jetstream', 'messaging', 'jetstream', 'JetStream', 'ExternalName', 'Primary', 21, ready, 6, 'halt-at-verify');
    const sipbridge = mk('sipbridge', 'voice', 'sipbridge', 'SIPbridge', 'External', 'Primary', 5, ready, 3, 'stale-once');
    const rtpbridge = mk('rtpbridge', 'voice', 'rtpbridge', 'RTPbridge', 'ExternalName', 'Primary', 12, ready, 4, 'lost-response-once');

    // PXC starts with an operation already halted at verification, requested a few minutes ago.
    const pxcPlan = pxc.plan('Failover');
    const pxcHaltAt = pxcPlan.length - 2;
    pxcPlan[pxcHaltAt] = { ...pxcPlan[pxcHaltAt]!, failSummary: failSummaryFor('pxc') };
    pxc.live = {
        id: uuidFrom('data/pxc/halted'),
        mode: 'Planned',
        target: 'Failover',
        requestedAt: now - 14 * MIN,
        startAt: now - 14 * MIN + 2 * SEC,
        steps: pxcPlan,
        haltAt: pxcHaltAt,
        generationBefore: 7,
        rev: 1,
        sig: ''
    };

    return [postgres, pxc, redis, jetstream, sipbridge, rtpbridge];
}

/** The step list a live operation runs, with the halting step's failure text filled in for services that halt. */
export function livePlan(svc: SimService, target: Site): { steps: SimStep[]; haltAt?: number } {
    const steps = svc.plan(target);
    if (svc.quirk === 'halt-at-verify') {
        const haltAt = steps.length - 1;
        steps[haltAt] = { ...steps[haltAt]!, failSummary: failSummaryFor('jetstream') };
        return { steps, haltAt };
    }
    return { steps };
}

export { DAY, HOUR, MIN, SEC, iso };
