import { computed, reactive } from 'vue';

import { isDemo, transport } from '@/api';
import { ApiError, isDefinitiveRefusal } from '@/api/errors';
import type { Capability, Operation, RequestMode, Service, Site } from '@/api/types';
import { type ErrorDescription, describeError } from '@/lib/messages';
import { capabilitiesFor, eligibleModes, isRequestMode } from '@/lib/modes';
import { newRequestId } from '@/lib/uuid';

import { auth, notifyUnauthorized } from './auth';

/**
 * One switchover intent: the request UUID, generated when the operator confirms, bound to one target and
 * one mode. It is kept through any ambiguous outcome (so the outcome can be looked up by that ID) and
 * dropped only when the server accepted it, definitively refused it, or the operator dismisses it. A new
 * confirmation always gets a new ID, so an ID is never reused for a different target or mode.
 */
export interface Intent {
    requestId: string;
    namespace: string;
    name: string;
    target: Site;
    mode: RequestMode;
    revision: string;
    startedAt: number;
}

/** The recorded operation is the one this intent asked for: same ID, target and mode. */
export const matchesIntent = (op: Operation, intent: Intent): boolean => op.id === intent.requestId && op.target === intent.target && op.mode === intent.mode;

/**
 * How a request was found to be recorded: the POST itself, a lookup that followed an unknown outcome,
 * the operation list refresh, or a lookup of a request saved before a page reload.
 */
export type RecordedSource = 'submit' | 'lookup' | 'history' | 'restore';

export interface SwitchoverState {
    /** The confirmation dialog is showing. */
    open: boolean;
    /**
     * review: the operator is reading the confirmation.
     * submitting: the single POST is in flight.
     * unknown: the POST outcome is not known; `intent` is retained and looked up.
     */
    step: 'idle' | 'review' | 'submitting' | 'unknown';
    target: Site | null;
    /** The mode the operator chose. Null until chosen whenever Emergency is among the eligible modes. */
    mode: RequestMode | null;
    /** Planned was preselected because it was the only eligible mode (the simple planned flow). */
    modeAuto: boolean;
    /** The service as the operator reviewed it. Its revision is what is sent, unchanged, in If-Match. */
    snapshot: Service | null;
    /** The service changed after review (or a 412 said so): the operator must look again and acknowledge. */
    changed: boolean;
    acknowledged: boolean;
    /** After a 412 the snapshot is known to be old; wait for a newer read before allowing confirmation. */
    awaitingRefresh: boolean;
    error: ErrorDescription | null;
    intent: Intent | null;
    lookup: 'idle' | 'checking' | 'not-found' | 'failed';
    lookupError: ErrorDescription | null;
    /** Incremented when the view should read the service again now. */
    refreshRequests: number;
    live: Service | null;
    stale: boolean;
}

const storageKey = (ns: string, name: string) => `kfm:request:${isDemo ? 'demo' : 'live'}:${ns}/${name}`;

function loadIntent(ns: string, name: string): Intent | null {
    try {
        const raw = sessionStorage.getItem(storageKey(ns, name));
        const v = raw ? (JSON.parse(raw) as Partial<Intent>) : null;
        if (!v || typeof v.requestId !== 'string' || (v.target !== 'Primary' && v.target !== 'Failover')) return null;
        // Intents saved before modes existed were all Planned.
        const mode = v.mode === undefined ? 'Planned' : v.mode;
        return isRequestMode(mode) ? ({ ...v, mode } as Intent) : null;
    } catch {
        return null;
    }
}

function saveIntent(i: Intent | null, ns: string, name: string) {
    try {
        if (i) sessionStorage.setItem(storageKey(ns, name), JSON.stringify(i));
        else sessionStorage.removeItem(storageKey(ns, name));
    } catch {
        // Storage unavailable: the intent still lives in memory for this page.
    }
}

export function createSwitchover(namespace: string, name: string) {
    const state = reactive<SwitchoverState>({
        open: false,
        step: 'idle',
        target: null,
        mode: null,
        modeAuto: false,
        snapshot: null,
        changed: false,
        acknowledged: false,
        awaitingRefresh: false,
        error: null,
        intent: null,
        lookup: 'idle',
        lookupError: null,
        refreshRequests: 0,
        live: null,
        stale: false
    });

    // Synchronous guards: reactive state only updates on the next render, so a fast double click or
    // Enter-then-click could otherwise reach the handler twice.
    let sending = false;
    let checking = false;

    const capability = computed<Capability | undefined>(() =>
        state.live && state.mode ? capabilitiesFor(state.live, state.mode).find(c => c.target === state.target) : undefined
    );

    /** The modes the server reports as allowed now for the reviewed target. Only these are offered. */
    const choices = computed<RequestMode[]>(() => eligibleModes(state.live ?? state.snapshot, state.target));

    /** True for the simple planned flow: Planned is the only eligible mode, so there is nothing to choose. */
    const plannedOnly = computed(() => choices.value.length === 1 && choices.value[0] === 'Planned');

    /** Why confirmation is unavailable right now, in plain words; null when it may proceed. */
    const confirmBlock = computed<string | null>(() => {
        if (state.step !== 'review') return 'No confirmation is in progress.';
        if (auth.session?.user.role !== 'Operator') return 'Your account is read-only.';
        if (state.stale || !state.live) return 'Waiting for a fresh read of the service. Submissions are disabled while data is stale.';
        if (state.awaitingRefresh) return 'Refreshing the service before you can confirm again.';
        if (!state.mode) return choices.value.length ? 'Choose planned or emergency failover.' : 'This target is no longer available for this service.';
        if (!capability.value?.allowed) {
            return state.mode === 'Emergency' ? 'Emergency failover to this target is no longer available for this service.' : 'This target is no longer available for this service.';
        }
        if (state.changed && !state.acknowledged) return 'Review the updated details and tick the box to confirm again.';
        return null;
    });

    const locked = computed(() => state.step === 'submitting' || state.intent !== null);

    function reset() {
        state.open = false;
        state.step = state.intent ? 'unknown' : 'idle';
        state.target = null;
        state.mode = null;
        state.modeAuto = false;
        state.snapshot = null;
        state.changed = false;
        state.acknowledged = false;
        state.awaitingRefresh = false;
        state.error = null;
    }

    function setIntent(i: Intent | null) {
        state.intent = i;
        state.lookup = 'idle';
        state.lookupError = null;
        saveIntent(i, namespace, name);
    }

    /** The operation is recorded server-side under the intent's ID. */
    function resolved() {
        setIntent(null);
        reset();
    }

    // Every way a request can turn out to be recorded is reported here, with how we learned it, so the
    // view can navigate after an explicit action and merely notify when it was found in the background.
    const listeners = new Set<(op: Operation, source: RecordedSource) => void>();
    function recorded(op: Operation, source: RecordedSource) {
        resolved();
        for (const l of listeners) l(op, source);
    }
    function onRecorded(fn: (op: Operation, source: RecordedSource) => void) {
        listeners.add(fn);
        return () => void listeners.delete(fn);
    }

    function open(service: Service, target: Site) {
        if (state.step === 'submitting') return;
        if (state.intent) {
            // An earlier request may exist. Show its status instead of starting another.
            state.open = true;
            state.step = 'unknown';
            return;
        }
        state.open = true;
        state.step = 'review';
        state.target = target;
        state.snapshot = service;
        // Planned-only choices keep the simple planned flow. Whenever Emergency is eligible, nothing is preselected:
        // the operator picks the mode explicitly.
        const eligible = eligibleModes(service, target);
        state.mode = eligible.length === 1 && eligible[0] === 'Planned' ? 'Planned' : null;
        state.modeAuto = state.mode !== null;
        state.changed = false;
        state.acknowledged = false;
        state.awaitingRefresh = false;
        state.error = null;
    }

    /** An explicit mode choice. Only a mode the server currently reports as eligible can be chosen. */
    function setMode(mode: RequestMode) {
        if (state.step !== 'review' || !choices.value.includes(mode)) return;
        state.mode = mode;
        state.modeAuto = false;
    }

    function close() {
        if (state.step === 'submitting') return;
        reset();
    }

    function sync(live: Service | null, stale: boolean) {
        state.live = live;
        state.stale = stale;
        if (state.open && state.step === 'review' && live && state.snapshot) {
            if (live.revision !== state.snapshot.revision) {
                // Show the operator what changed, and make them confirm what they now see.
                state.snapshot = live;
                state.changed = true;
                state.acknowledged = false;
                state.awaitingRefresh = false;
            }
            // A preselected Planned stands only while Planned is the sole eligible mode; Emergency is never preselected.
            if (state.modeAuto && !plannedOnly.value) {
                state.mode = null;
                state.modeAuto = false;
            } else if (!state.mode && plannedOnly.value) {
                state.mode = 'Planned';
                state.modeAuto = true;
            }
        }
    }

    /**
     * The single POST. Resolves with the operation when the server accepted (or read back) it. It is only ever
     * called from an explicit confirm click and never retried: an unknown outcome is looked up by GET instead.
     */
    async function submit(): Promise<Operation | null> {
        if (sending || state.step !== 'review' || confirmBlock.value !== null || !state.snapshot || !state.target || !state.mode) return null;
        sending = true;
        const { snapshot, target, mode } = state;
        const intent: Intent = { requestId: newRequestId(), namespace, name, target, mode, revision: snapshot.revision, startedAt: Date.now() };
        state.step = 'submitting';
        state.error = null;
        // Persist before sending so a reload mid-flight still knows which ID to look up.
        setIntent(intent);
        try {
            const result = await transport().submitOperation(namespace, name, {
                ifMatch: snapshot.revision,
                body: { requestId: intent.requestId, mode, target }
            });
            if (!matchesIntent(result.operation, intent)) {
                // Never treat a different target or mode as this request. Keep the ID and let the operator look it up.
                state.step = 'unknown';
                state.error = null;
                state.lookup = 'failed';
                state.lookupError = mismatch;
                return null;
            }
            recorded(result.operation, 'submit');
            return result.operation;
        } catch (e) {
            const err = e instanceof ApiError ? e : new ApiError('malformed', 'Unexpected failure.');
            if (isDefinitiveRefusal(err)) {
                // The server refused without recording anything: this intent is over. A new confirmation gets a new ID.
                setIntent(null);
                state.step = 'review';
                state.error = describeError(err);
                if (err.status === 401) {
                    notifyUnauthorized();
                    reset();
                } else if (err.status === 412 || err.status === 428) {
                    state.changed = true;
                    state.acknowledged = false;
                    state.awaitingRefresh = true;
                    state.refreshRequests++;
                } else {
                    state.refreshRequests++;
                }
                return null;
            }
            // Ambiguous: keep the intent (and its UUID) and look it up. The POST is not repeated.
            state.step = 'unknown';
            state.error = describeError(err);
            return null;
        } finally {
            sending = false;
            if (state.step === 'unknown' && state.intent && state.lookup === 'idle') void check();
        }
    }

    const mismatch: ErrorDescription = {
        title: 'The recorded operation does not match this request.',
        message: 'Its target or mode differs from what you confirmed. Open the operation history to see what is recorded for this service.',
        transient: false
    };

    /** Look up the retained request ID. A read, safe to repeat. */
    async function check(source: RecordedSource = 'lookup'): Promise<Operation | null> {
        const intent = state.intent;
        if (!intent || checking || sending) return null;
        checking = true;
        state.lookup = 'checking';
        state.lookupError = null;
        state.refreshRequests++;
        try {
            const op = await transport().getOperation(namespace, name, intent.requestId);
            if (state.intent?.requestId !== intent.requestId) return null;
            if (matchesIntent(op, intent)) {
                recorded(op, source);
                return op;
            }
            state.lookup = 'failed';
            state.lookupError = mismatch;
            return null;
        } catch (e) {
            if (state.intent?.requestId !== intent.requestId) return null;
            const err = e instanceof ApiError ? e : new ApiError('malformed', 'Unexpected failure.');
            if (err.status === 401) notifyUnauthorized();
            if (err.status === 404) {
                state.lookup = 'not-found';
            } else {
                state.lookup = 'failed';
                state.lookupError = describeError(err);
            }
            return null;
        } finally {
            checking = false;
        }
    }

    /**
     * Called with each refreshed operation list. If the retained request ID now appears, the earlier
     * submission did land; resolve it without any further write.
     */
    function observe(ops: readonly Operation[]): Operation | null {
        const intent = state.intent;
        if (!intent || state.step === 'submitting') return null;
        const match = ops.find(o => matchesIntent(o, intent));
        if (!match) return null;
        recorded(match, 'history');
        return match;
    }

    /** Forget an unresolved request. A new confirmation will use a new ID; the revision check still protects against doubles. */
    function dismissUnresolved() {
        if (state.step === 'submitting') return;
        setIntent(null);
        reset();
    }

    const restored = loadIntent(namespace, name);
    if (restored) {
        state.intent = restored;
        state.step = 'unknown';
        void check('restore');
    }

    return { state, capability, choices, plannedOnly, confirmBlock, locked, open, setMode, close, sync, submit, check, observe, dismissUnresolved, onRecorded };
}

export type Switchover = ReturnType<typeof createSwitchover>;

// One controller per service for the life of the page, so an operation in flight or an unresolved request
// survives navigating away from the service and back.
const registry = new Map<string, Switchover>();

export function useSwitchover(namespace: string, name: string): Switchover {
    const key = `${namespace}/${name}`;
    let s = registry.get(key);
    if (!s) {
        s = createSwitchover(namespace, name);
        registry.set(key, s);
    }
    return s;
}

export function resetSwitchoversForTests() {
    registry.clear();
}
