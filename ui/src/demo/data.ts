// LOCAL DEMO DATA. Invented services and results, used only by builds made with `--mode demo`.
// Nothing here represents real infrastructure, and a normal build never contains this file.
import type { Action, Operation, OperationMode, Phase, Publication, Readiness, Site } from '@/api/types';

export interface SimStep {
    phase: Phase;
    label: string;
    summary: string;
    /** Result text if this step is the one that halts the operation. */
    failSummary?: string;
    ms: number;
}

export type Quirk = 'stale-once' | 'lost-response-once' | 'halt-at-verify';

export interface SimLive {
    id: string;
    target: Site;
    requestedAt: number;
    startAt: number;
    steps: SimStep[];
    /** Index of the step whose verification fails and halts the operation. */
    haltAt?: number;
    generationBefore: number;
}

export interface SimService {
    namespace: string;
    name: string;
    label: string;
    publication: Publication;
    clusters: Record<Site, string>;
    readiness: Record<Site, Readiness>;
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
}

const SEC = 1000;
const MIN = 60 * SEC;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

const site = (s: Site) => (s === 'Primary' ? 'Primary' : 'Failover');

type Row = [Phase, string, string, number?];
const PRE: Phase = 'ExecutingPreActions';
const RES: Phase = 'UpdatingResources';
const POST: Phase = 'ExecutingPostActions';

const steps = (rows: Row[]): SimStep[] => rows.map(([phase, label, summary, ms]) => ({ phase, label, summary, ms: ms ?? 2600 }));

const PLANS: Record<string, (t: Site) => SimStep[]> = {
    postgresql: t =>
        steps([
            [PRE, 'Check replication lag', 'The standby is 0.4 s behind the writer.'],
            [PRE, 'Fence and drain the current writer', 'Pooled and direct client paths are closed. The replica replayed the final WAL position.'],
            [PRE, `Promote the ${site(t)} writer`, 'CloudNativePG switched timelines using the former writer’s demotion token.'],
            [RES, 'Publish both PostgreSQL aliases', `The pooled and direct aliases now select the ${site(t)} site.`],
            [POST, 'Verify writes and reverse replay', 'A committed test marker replayed on the former writer.'],
            [POST, 'Verify admission gates reopen', 'Client admission is open on the new site.']
        ]),
    pxc: t =>
        steps([
            [PRE, 'Check cluster sync state', 'All nodes report Synced.'],
            [PRE, 'Fence, drain and promote PXC', 'Application connections settled and the target reached the final GTID before promotion.'],
            [RES, `Publish the ${site(t)} endpoint`, `ExternalName now points at the ${site(t)} site.`],
            [POST, 'Verify cluster quorum', `Quorum holds on the ${site(t)} cluster.`],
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
            [PRE, `Restore the snapshot at the ${site(t)} site`, 'Restored stream and consumer positions agree with the snapshot.'],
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

/** A finished operation, with action timestamps laid end to end from `start`. */
function finishedOperation(
    id: string,
    mode: OperationMode,
    target: Site,
    state: Operation['state'],
    requestedAt: number,
    plan: SimStep[],
    gens: { before: number; after: number },
    failAt?: number
): Operation {
    const startedAt = requestedAt + 2 * SEC;
    let t = startedAt;
    const actions: Action[] = [];
    let phase: Phase | undefined;
    for (let i = 0; i < plan.length; i++) {
        const s = plan[i]!;
        if (failAt !== undefined && i > failAt) {
            actions.push({ label: s.label, phase: s.phase, state: 'Pending' });
            continue;
        }
        const failed = failAt === i;
        actions.push({
            label: s.label,
            phase: s.phase,
            state: failed ? 'Failed' : 'Succeeded',
            summary: failed ? (s.failSummary ?? 'The check did not pass.') : s.summary,
            startedAt: iso(t),
            completedAt: iso(t + s.ms)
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
        if (outcomes[i] === 'fail') {
            const failAt = p.length - 2;
            p[failAt] = { ...p[failAt]!, failSummary: failSummaryFor(key) };
            ops.push(finishedOperation(id, 'Planned', target, 'Failed', requestedAt, p, { before: gen, after: gen }, failAt));
            continue; // the verified site does not move
        }
        const mode: OperationMode = outcomes[i] === 'legacy' ? 'Legacy' : 'Planned';
        ops.push(finishedOperation(id, mode, target, 'Succeeded', requestedAt, p, { before: gen, after: gen + 1 }));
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
        quirk?: Quirk
    ): SimService => ({
        namespace,
        name,
        label,
        publication,
        clusters: { Primary: 'zc-stg-primary', Failover: 'zc-stg-failover' },
        readiness: { ...readiness },
        activeSite,
        generation,
        history: buildHistory(key, namespace, name, historyCount, activeSite, generation, now, historyCount > 8 ? 40 * DAY : 14 * DAY, PLANS[key]!),
        live: null,
        quirk,
        quirkUsed: false,
        rev: 1,
        sig: '',
        plan: t => PLANS[key]!(t)
    });

    const ready: Record<Site, Readiness> = { Primary: 'Ready', Failover: 'Ready' };
    const postgres = mk('postgresql', 'data', 'postgresql', 'PostgreSQL', 'ExternalName', 'Primary', 14, ready, 34);
    const pxc = mk('pxc', 'data', 'pxc', 'PXC', 'ExternalName', 'Primary', 7, { Primary: 'Ready', Failover: 'NotReady' }, 5);
    const redis = mk('redis', 'cache', 'redis', 'Redis', 'ExternalName', 'Failover', 9, ready, 4);
    const jetstream = mk('jetstream', 'messaging', 'jetstream', 'JetStream', 'ExternalName', 'Primary', 21, ready, 6, 'halt-at-verify');
    const sipbridge = mk('sipbridge', 'voice', 'sipbridge', 'SIPbridge', 'External', 'Primary', 5, ready, 3, 'stale-once');
    const rtpbridge = mk('rtpbridge', 'voice', 'rtpbridge', 'RTPbridge', 'ExternalName', 'Primary', 12, ready, 4, 'lost-response-once');

    // PXC starts with an operation already halted at verification, requested a few minutes ago.
    const pxcPlan = pxc.plan('Failover');
    const pxcHaltAt = pxcPlan.length - 2;
    pxcPlan[pxcHaltAt] = { ...pxcPlan[pxcHaltAt]!, failSummary: failSummaryFor('pxc') };
    pxc.live = { id: uuidFrom('data/pxc/halted'), target: 'Failover', requestedAt: now - 14 * MIN, startAt: now - 14 * MIN + 2 * SEC, steps: pxcPlan, haltAt: pxcHaltAt, generationBefore: 7 };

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
