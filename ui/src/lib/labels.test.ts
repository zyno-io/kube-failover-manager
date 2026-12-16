import { describe, expect, it } from 'vitest';

import type { Readiness } from '@/api/types';

import { STALE_READINESS_HINT, observationBadge, observationHint, readinessBadge } from './labels';

describe('site observation readiness', () => {
    it('shows a fresh observation as its readiness value', () => {
        expect(observationBadge({ readiness: 'Ready' })).toEqual(readinessBadge('Ready'));
        expect(observationBadge({ readiness: 'NotReady', stale: false })).toEqual(readinessBadge('NotReady'));
    });

    it('keeps the last result of a stale observation without its own tone', () => {
        expect(observationBadge({ readiness: 'Ready', stale: true })).toMatchObject({ label: 'Stale: ready', tone: 'warning', icon: 'clock' });
        expect(observationBadge({ readiness: 'NotReady', stale: true })).toMatchObject({ label: 'Stale: not ready', tone: 'warning' });
        for (const readiness of ['Ready', 'NotReady', 'Standby', 'Unknown'] as Readiness[]) {
            const badge = observationBadge({ readiness, stale: true });
            expect(badge.tone).not.toBe('success');
            expect(badge.label).not.toBe(readinessBadge(readiness).label);
        }
    });

    it('explains staleness ahead of the coordinator message or the readiness meaning', () => {
        expect(observationHint({ readiness: 'Ready' })).toBeUndefined();
        expect(observationHint({ readiness: 'NotReady', message: 'No ready endpoints observed.' })).toBe('No ready endpoints observed.');
        expect(observationHint({ readiness: 'Standby' })).toBe(readinessBadge('Standby').hint);
        expect(observationHint({ readiness: 'Ready', stale: true })).toBe(STALE_READINESS_HINT);
        expect(observationHint({ readiness: 'Ready', stale: true, message: 'Peer cluster did not respond.' })).toBe(`${STALE_READINESS_HINT} Peer cluster did not respond.`);
    });
});
