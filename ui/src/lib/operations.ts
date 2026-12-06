import type { Operation } from '@/api/types';

import { parseTime } from './format';

export function progressOf(op: Operation): { done: number; total: number } {
    const total = op.actions.length;
    const done = op.actions.filter(a => a.state === 'Succeeded' || a.state === 'Skipped').length;
    return { done, total };
}

/** Elapsed time from start (or request) to completion, or to `now` while the operation is still live. */
export function durationMs(op: Operation, now: number): number | null {
    const from = parseTime(op.startedAt) ?? parseTime(op.requestedAt);
    if (from === null) return null;
    const to = parseTime(op.completedAt);
    if (to !== null) return Math.max(0, to - from);
    return op.state === 'Queued' || op.state === 'Running' ? Math.max(0, now - from) : null;
}

export function generationText(op: Operation): string {
    const { activeGenerationBefore: a, activeGenerationAfter: b } = op;
    if (a !== undefined && b !== undefined) return a === b ? `${a}` : `${a} → ${b}`;
    if (a !== undefined) return `${a}`;
    return '—';
}

/** Newest first, stable by ID: the order the API promises, re-applied after merging pages. */
export function mergeOperations(...lists: readonly (readonly Operation[])[]): Operation[] {
    const byId = new Map<string, Operation>();
    // Earlier lists win: the live first page replaces anything an older page carried.
    for (const list of lists) for (const op of list) if (!byId.has(op.id)) byId.set(op.id, op);
    return [...byId.values()].sort((x, y) => (parseTime(y.requestedAt) ?? 0) - (parseTime(x.requestedAt) ?? 0) || (x.id < y.id ? 1 : -1));
}

export const operationPath = (namespace: string, name: string, id: string) => ({
    name: 'operation',
    params: { namespace, name, operationId: id }
});
