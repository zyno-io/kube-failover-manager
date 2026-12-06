import type { Capability, Operation, RecoveryPoint, RequestMode, Service, Site } from '@/api/types';

import { parseTime } from './format';

export const REQUEST_MODES: readonly RequestMode[] = ['Planned', 'Emergency'];

export interface ModeCapability {
    mode: RequestMode;
    capability: Capability;
}

/** Capability list the server reported for one mode. Emergency is absent for planned-only profiles. */
export function capabilitiesFor(service: Service, mode: RequestMode): Capability[] {
    return mode === 'Planned' ? service.plannedTargets : (service.emergencyTargets ?? []);
}

/** Every mode the server reported for this target, allowed or not, Planned first. */
export function modesFor(service: Service | null | undefined, target: Site | null | undefined): ModeCapability[] {
    if (!service || !target) return [];
    const out: ModeCapability[] = [];
    for (const mode of REQUEST_MODES) {
        const capability = capabilitiesFor(service, mode).find(c => c.target === target);
        if (capability) out.push({ mode, capability });
    }
    return out;
}

/** Modes the server reports as allowed now for this target. Only these may be offered for submission. */
export function eligibleModes(service: Service | null | undefined, target: Site | null | undefined): RequestMode[] {
    return modesFor(service, target)
        .filter(m => m.capability.allowed)
        .map(m => m.mode);
}

/** True when the profile reports any emergency target at all. False means a planned-only profile. */
export const offersEmergency = (service: Service): boolean => (service.emergencyTargets?.length ?? 0) > 0;

/** Every target the server reported in any mode, in a stable order. */
export function reportedTargets(service: Service): Site[] {
    const seen = new Set<Site>();
    for (const c of [...service.plannedTargets, ...(service.emergencyTargets ?? [])]) seen.add(c.target);
    return [...seen];
}

export const isRequestMode = (v: unknown): v is RequestMode => v === 'Planned' || v === 'Emergency';

// ---------------------------------------------------------------- recovery points

export type RecoveryRead = { kind: 'none' } | { kind: 'invalid'; why: string } | { kind: 'ok'; point: RecoveryPoint };

const nonEmpty = (v: unknown, max: number): v is string => typeof v === 'string' && v.trim().length > 0 && v.length <= max;

/**
 * The recorded recovery point of an operation, validated. A malformed report is never treated as approvable:
 * the operator must see the exact position and the data-loss disclosure the server reported, or nothing.
 */
export function readRecoveryPoint(op: Operation | null | undefined): RecoveryRead {
    const raw: unknown = op?.emergencyRecovery;
    if (raw === undefined || raw === null) return { kind: 'none' };
    if (typeof raw !== 'object' || Array.isArray(raw)) return { kind: 'invalid', why: 'not an object' };
    const p = raw as Record<string, unknown>;
    if (!nonEmpty(p.id, 253)) return { kind: 'invalid', why: 'missing id' };
    if (!nonEmpty(p.position, 512)) return { kind: 'invalid', why: 'missing position' };
    if (!nonEmpty(p.possibleDataLoss, 1024)) return { kind: 'invalid', why: 'missing data-loss disclosure' };
    if (p.approvedAt !== undefined && parseTime(p.approvedAt as string) === null) return { kind: 'invalid', why: 'unreadable approval time' };
    return { kind: 'ok', point: raw as RecoveryPoint };
}

/** An Emergency operation that still holds the slot. */
export const isLiveEmergency = (op: Operation | null | undefined): op is Operation => !!op && op.mode === 'Emergency' && (op.state === 'Queued' || op.state === 'Running');

/** The operation is waiting for an operator to approve its recorded point (valid or not). */
export function awaitingApproval(op: Operation | null | undefined): boolean {
    if (!isLiveEmergency(op)) return false;
    const r = readRecoveryPoint(op);
    return r.kind === 'invalid' || (r.kind === 'ok' && !r.point.approvedAt);
}

/** A point can be approved only when it is valid, pending, and the operation carries a revision for If-Match. */
export function approvablePoint(op: Operation | null | undefined): RecoveryPoint | null {
    if (!isLiveEmergency(op) || !nonEmpty(op.revision, 1024)) return null;
    const r = readRecoveryPoint(op);
    return r.kind === 'ok' && !r.point.approvedAt ? r.point : null;
}

/** Everything the operator confirms: the exact point and the operation revision it was reviewed at. */
export const evidenceKey = (op: Operation, point: RecoveryPoint): string => JSON.stringify([op.id, op.revision ?? '', point.id, point.position, point.possibleDataLoss]);
