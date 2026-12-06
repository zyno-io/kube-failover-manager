import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '@/api/errors';

import { auth } from './auth';
import { setNowForTests } from './useNow';
import { ACTIVE_POLL_MS, IDLE_POLL_MS, usePoller } from './usePoller';

const flush = () => vi.advanceTimersByTimeAsync(0);

function fakeDocument() {
    const doc = Object.assign(new EventTarget(), { visibilityState: 'visible' as 'visible' | 'hidden' });
    vi.stubGlobal('document', doc);
    return doc;
}

beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
    // useNow's shared clock captured wall time at module load; align it with the frozen fake time.
    setNowForTests(Date.now());
    vi.spyOn(Math, 'random').mockReturnValue(0);
    auth.status = 'loading';
    auth.reason = null;
});

afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
});

describe('usePoller', () => {
    it('reads at the cadence the caller picks per result', async () => {
        const fetch = vi.fn().mockResolvedValueOnce('idle').mockResolvedValueOnce('busy').mockResolvedValue('busy');
        const p = usePoller<string>({ fetch, interval: d => (d === 'busy' ? ACTIVE_POLL_MS : IDLE_POLL_MS) });
        await flush();
        expect(fetch).toHaveBeenCalledTimes(1);

        await vi.advanceTimersByTimeAsync(IDLE_POLL_MS - 1);
        expect(fetch).toHaveBeenCalledTimes(1);
        await vi.advanceTimersByTimeAsync(1);
        expect(fetch).toHaveBeenCalledTimes(2);
        expect(p.data.value).toBe('busy');

        await vi.advanceTimersByTimeAsync(ACTIVE_POLL_MS);
        expect(fetch).toHaveBeenCalledTimes(3);
        p.stop();
    });

    it('backs off failed reads, keeps the last data marked stale, and recovers', async () => {
        const fetch = vi
            .fn()
            .mockResolvedValueOnce('good')
            .mockRejectedValueOnce(new ApiError('network', 'down'))
            .mockRejectedValueOnce(new ApiError('network', 'down'))
            .mockResolvedValue('good again');
        const p = usePoller<string>({ fetch, interval: () => IDLE_POLL_MS });
        await flush();
        expect(p.stale.value).toBe(false);

        await vi.advanceTimersByTimeAsync(IDLE_POLL_MS); // second read fails
        expect(p.data.value).toBe('good');
        expect(p.error.value?.kind).toBe('network');
        expect(p.stale.value).toBe(true);
        expect(p.failures.value).toBe(1);

        await vi.advanceTimersByTimeAsync(1_999); // first backoff is 2s
        expect(fetch).toHaveBeenCalledTimes(2);
        await vi.advanceTimersByTimeAsync(1); // third read fails
        expect(fetch).toHaveBeenCalledTimes(3);
        expect(p.failures.value).toBe(2);

        await vi.advanceTimersByTimeAsync(3_999); // then 4s
        expect(fetch).toHaveBeenCalledTimes(3);
        await vi.advanceTimersByTimeAsync(1);
        expect(fetch).toHaveBeenCalledTimes(4);
        expect(p.data.value).toBe('good again');
        expect(p.stale.value).toBe(false);
        expect(p.failures.value).toBe(0);
        p.stop();
    });

    it('is not stale when there is nothing retained to be stale', async () => {
        const p = usePoller<string>({ fetch: () => Promise.reject(new ApiError('network', 'down')), interval: () => IDLE_POLL_MS });
        await flush();
        expect(p.data.value).toBeNull();
        expect(p.error.value).not.toBeNull();
        expect(p.stale.value).toBe(false);
        p.stop();
    });

    it('discards a superseded result', async () => {
        const resolvers: ((v: string) => void)[] = [];
        const signals: AbortSignal[] = [];
        const fetch = vi.fn((signal: AbortSignal) => {
            signals.push(signal);
            return new Promise<string>(r => resolvers.push(r));
        });
        const p = usePoller<string>({ fetch, interval: () => IDLE_POLL_MS });
        await flush();
        void p.refresh(); // supersedes the first read
        await flush();
        expect(signals[0]!.aborted).toBe(true);

        resolvers[1]!('newer');
        await flush();
        resolvers[0]!('older, arrived late');
        await flush();
        expect(p.data.value).toBe('newer');
        p.stop();
    });

    it('stops polling on 401 and reports the sign-in loss', async () => {
        const doc = fakeDocument();
        auth.status = 'signed-in';
        auth.session = { user: { displayName: 'Operator', role: 'Operator' }, environment: 'Test', coordinatorClusterId: 'standby' };
        const fetch = vi.fn().mockRejectedValue(new ApiError('http', 'Sign-in required', 401));
        const p = usePoller<string>({ fetch, interval: () => IDLE_POLL_MS });
        await flush();
        expect(auth.status).toBe('signed-out');
        expect(auth.reason).toBe('expired');
        expect(auth.session).toBeNull();
        await vi.advanceTimersByTimeAsync(5 * 60_000);
        doc.dispatchEvent(new Event('visibilitychange'));
        await flush();
        expect(fetch).toHaveBeenCalledTimes(1);
        p.stop();
    });

    it('stops automatic polling on 404 but still allows a manual read', async () => {
        const fetch = vi.fn().mockRejectedValue(new ApiError('http', 'Not found', 404));
        const p = usePoller<string>({ fetch, interval: () => IDLE_POLL_MS });
        await flush();
        expect(p.gone.value).toBe(true);
        await vi.advanceTimersByTimeAsync(60_000);
        expect(fetch).toHaveBeenCalledTimes(1);
        await p.refresh();
        expect(fetch).toHaveBeenCalledTimes(2);
        p.stop();
    });

    it('does not poll while the tab is hidden, and reads at once when it is shown again', async () => {
        const doc = fakeDocument();
        const fetch = vi.fn().mockResolvedValue('ok');
        const p = usePoller<string>({ fetch, interval: () => IDLE_POLL_MS });
        await flush();
        expect(fetch).toHaveBeenCalledTimes(1);

        doc.visibilityState = 'hidden';
        await vi.advanceTimersByTimeAsync(IDLE_POLL_MS * 3);
        expect(fetch).toHaveBeenCalledTimes(1);

        doc.visibilityState = 'visible';
        doc.dispatchEvent(new Event('visibilitychange'));
        await flush();
        expect(fetch).toHaveBeenCalledTimes(2);
        p.stop();
    });

    it('stops cleanly: no reads after stop()', async () => {
        const fetch = vi.fn().mockResolvedValue('ok');
        const p = usePoller<string>({ fetch, interval: () => ACTIVE_POLL_MS });
        await flush();
        p.stop();
        await vi.advanceTimersByTimeAsync(60_000);
        expect(fetch).toHaveBeenCalledTimes(1);
    });
});
