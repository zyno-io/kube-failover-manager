import { computed, getCurrentScope, onScopeDispose, ref, shallowRef } from 'vue';

import { ApiError } from '@/api/errors';

import { notifyUnauthorized } from './auth';
import { useNow } from './useNow';

export const IDLE_POLL_MS = 10_000;
export const ACTIVE_POLL_MS = 2_000;
const MIN_STALE_MS = 30_000;
const MAX_BACKOFF_MS = 60_000;
const BASE_BACKOFF_MS = 2_000;

export interface PollerOptions<T> {
    /** One read. It must honour `signal` so a superseded read can be cancelled. */
    fetch(signal: AbortSignal): Promise<T>;
    /** Delay before the next read after a success, or null for manual refresh only. */
    interval(data: T): number | null;
    onData?(data: T, previous: T | null): void;
}

const isVisible = () => typeof document === 'undefined' || document.visibilityState === 'visible';

/**
 * Reads on a schedule for as long as the tab is visible:
 * - the caller picks the cadence per result (ten seconds idle, two seconds in a transition);
 * - failures back off exponentially and keep the last good data, marked stale;
 * - returning to the tab, regaining focus or coming back online reads immediately;
 * - a newer read cancels an older one, and a superseded result is discarded.
 * A 401 stops polling and reports the sign-in loss; a 404 stops it and sets `gone`.
 */
export function usePoller<T>(options: PollerOptions<T>) {
    const data = shallowRef<T | null>(null);
    const error = shallowRef<ApiError | null>(null);
    const fetching = ref(false);
    const failures = ref(0);
    const lastSuccessAt = ref<number | null>(null);
    const nextAttemptAt = ref<number | null>(null);
    const gone = ref(false);
    const intervalMs = ref(IDLE_POLL_MS);
    const now = useNow();

    let seq = 0;
    let controller: AbortController | null = null;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let disposed = false;
    let unauthorized = false;
    let lastStart = 0;

    const stale = computed(() => {
        if (data.value === null) return false;
        if (failures.value > 0) return true;
        return lastSuccessAt.value !== null && now.value - lastSuccessAt.value > Math.max(MIN_STALE_MS, intervalMs.value * 3);
    });

    function clearTimer() {
        clearTimeout(timer);
        timer = undefined;
        nextAttemptAt.value = null;
    }

    function backoff(): number {
        const exp = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * 2 ** (failures.value - 1));
        return Math.round(exp + Math.random() * exp * 0.2);
    }

    function schedule() {
        clearTimer();
        if (disposed || unauthorized || gone.value) return;
        let delay: number | null;
        if (failures.value > 0) delay = backoff();
        else delay = data.value === null ? IDLE_POLL_MS : options.interval(data.value);
        if (delay === null) return;
        if (failures.value === 0) intervalMs.value = delay;
        nextAttemptAt.value = Date.now() + delay;
        timer = setTimeout(() => {
            timer = undefined;
            nextAttemptAt.value = null;
            // A hidden tab does not poll; becoming visible again reads immediately.
            if (isVisible()) void run();
        }, delay);
    }

    async function run(): Promise<void> {
        if (disposed) return;
        clearTimer();
        controller?.abort();
        const mine = ++seq;
        const ctl = new AbortController();
        controller = ctl;
        fetching.value = true;
        lastStart = Date.now();
        try {
            const result = await options.fetch(ctl.signal);
            if (disposed || mine !== seq) return;
            const previous = data.value;
            data.value = result;
            error.value = null;
            failures.value = 0;
            gone.value = false;
            unauthorized = false;
            lastSuccessAt.value = Date.now();
            options.onData?.(result, previous);
        } catch (e) {
            if (disposed || mine !== seq) return;
            // Transports normalise everything to ApiError; anything else is a bug worth surfacing, not hiding.
            const err = e instanceof ApiError ? e : new ApiError('malformed', e instanceof Error ? e.message : 'Unexpected failure.');
            if (err.kind === 'aborted') return;
            error.value = err;
            failures.value++;
            if (err.status === 401) {
                unauthorized = true;
                notifyUnauthorized();
            } else if (err.status === 404) {
                gone.value = true;
            }
        } finally {
            if (mine === seq) fetching.value = false;
        }
        schedule();
    }

    function refreshIfIdle() {
        // Visibility and focus fire together; one read is enough.
        if (!disposed && !unauthorized && !gone.value && isVisible() && Date.now() - lastStart > 1000) void run();
    }

    function onVisibility() {
        if (isVisible()) refreshIfIdle();
    }

    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onVisibility);
    if (typeof window !== 'undefined') {
        window.addEventListener('focus', refreshIfIdle);
        window.addEventListener('online', refreshIfIdle);
    }

    function stop() {
        disposed = true;
        seq++;
        controller?.abort();
        clearTimer();
        if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVisibility);
        if (typeof window !== 'undefined') {
            window.removeEventListener('focus', refreshIfIdle);
            window.removeEventListener('online', refreshIfIdle);
        }
    }

    /** Stop polling without tearing down the listeners (sign-out); `refresh()` resumes. */
    function pause() {
        seq++;
        controller?.abort();
        fetching.value = false;
        unauthorized = true;
        clearTimer();
    }

    if (getCurrentScope()) onScopeDispose(stop);
    void run();

    return {
        data,
        error,
        fetching,
        failures,
        lastSuccessAt,
        nextAttemptAt,
        gone,
        stale,
        /** An explicit read now. Also resumes polling after a 401 pause. */
        refresh: () => {
            unauthorized = false;
            return run();
        },
        pause,
        stop
    };
}

export type Poller<T> = ReturnType<typeof usePoller<T>>;
