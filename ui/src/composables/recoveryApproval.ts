import { computed, reactive } from 'vue';

import { transport } from '@/api';
import { ApiError, isDefinitiveRefusal } from '@/api/errors';
import type { Operation, RecoveryPoint } from '@/api/types';
import { type ErrorDescription, describeError } from '@/lib/messages';
import { approvablePoint, evidenceKey, isLiveEmergency, readRecoveryPoint } from '@/lib/modes';

import { auth, notifyUnauthorized } from './auth';

/** The exact evidence the operator reviews and approves: one recovery point at one operation revision. */
export interface ApprovalEvidence {
    operationId: string;
    revision: string;
    point: RecoveryPoint;
    key: string;
}

/**
 * An approval that was sent. `unknown`: no trustworthy answer arrived, so it is read back, never re-sent.
 * `accepted`: the API recorded it, but the controller has not yet reported `approvedAt` for this point.
 */
export interface SentApproval {
    pointId: string;
    revision: string;
    status: 'unknown' | 'accepted';
}

export interface RecoveryApprovalState {
    open: boolean;
    /** review: the operator is reading the point. submitting: the single POST is in flight. unknown: its outcome is not known. */
    step: 'idle' | 'review' | 'submitting' | 'unknown';
    evidence: ApprovalEvidence | null;
    /** The evidence key the operator explicitly confirmed. Valid only while it equals the reviewed evidence. */
    confirmedKey: string | null;
    /** The point or revision changed after the dialog opened (or the server said so). */
    changed: boolean;
    /** After a refusal for stale evidence, wait for a newer read before anything can be confirmed again. */
    awaitingRefresh: boolean;
    error: ErrorDescription | null;
    sent: SentApproval | null;
    lookup: 'idle' | 'checking' | 'not-applied' | 'failed';
    lookupError: ErrorDescription | null;
    /** Plain-language result of the last readback, shown outside the dialog. */
    notice: ErrorDescription | null;
    refreshRequests: number;
    live: Operation | null;
    stale: boolean;
}

function evidenceOf(op: Operation | null | undefined): ApprovalEvidence | null {
    const point = approvablePoint(op);
    if (!op || !point) return null;
    return { operationId: op.id, revision: op.revision!, point: { ...point }, key: evidenceKey(op, point) };
}

export type ApprovalEvent = 'accepted' | 'applied';

export function createRecoveryApproval(namespace: string, name: string, operationId: string) {
    const state = reactive<RecoveryApprovalState>({
        open: false,
        step: 'idle',
        evidence: null,
        confirmedKey: null,
        changed: false,
        awaitingRefresh: false,
        error: null,
        sent: null,
        lookup: 'idle',
        lookupError: null,
        notice: null,
        refreshRequests: 0,
        live: null,
        stale: false
    });

    /** A read counts only if it is this route's operation and an Emergency one; anything else is a bad read. */
    const isThisEmergency = (op: Operation | null | undefined): op is Operation => !!op && op.id === operationId && op.mode === 'Emergency';

    // Synchronous guards against a double click reaching the handler twice before a re-render.
    let sending = false;
    let checking = false;
    /** Evidence the server refused as stale or mismatched; a read must show something else before reconfirming. */
    let refusedKey: string | null = null;

    const listeners = new Set<(e: ApprovalEvent) => void>();
    const emit = (e: ApprovalEvent) => listeners.forEach(l => l(e));
    function on(fn: (e: ApprovalEvent) => void) {
        listeners.add(fn);
        return () => void listeners.delete(fn);
    }

    const isOperator = computed(() => auth.session?.user.role === 'Operator');
    const liveEvidence = computed(() => evidenceOf(state.live));
    const confirmed = computed(() => !!state.evidence && state.confirmedKey === state.evidence.key);

    /** Why the review button is unavailable; null when the operator may open the review. */
    const reviewBlock = computed<string | null>(() => {
        const op = state.live;
        if (!isLiveEmergency(op)) return 'This operation is not waiting for a recovery-point approval.';
        const r = readRecoveryPoint(op);
        if (r.kind === 'none') return 'No recovery point is recorded yet. KFM records it after fencing the source.';
        if (r.kind === 'invalid' || !liveEvidence.value) {
            if (r.kind === 'ok' && r.point.approvedAt) return 'This recovery point is already approved.';
            return 'The recorded recovery point could not be read, so it cannot be approved here.';
        }
        if (!isOperator.value) return 'Read-only: your account cannot approve recovery points.';
        if (state.stale) return 'Data is stale. Waiting for a fresh read.';
        if (state.step === 'submitting') return 'An approval is being sent.';
        if (state.sent?.status === 'unknown') return 'An earlier approval has an unknown outcome. Check it first.';
        if (state.sent?.status === 'accepted' && state.sent.pointId === liveEvidence.value.point.id) return 'Approval accepted. Waiting for KFM to apply it.';
        return null;
    });

    /** Why the approve button is unavailable; null when it may be sent. */
    const approveBlock = computed<string | null>(() => {
        if (state.step !== 'review') return 'No approval is in progress.';
        if (!isOperator.value) return 'Your account is read-only.';
        if (state.stale || !state.live) return 'Waiting for a fresh read of the operation. Approval is disabled while data is stale.';
        if (state.awaitingRefresh) return 'Reading the operation again before you can confirm.';
        if (!liveEvidence.value || !state.evidence) {
            const r = readRecoveryPoint(state.live);
            if (r.kind === 'invalid') return 'The recorded recovery point could not be read. Nothing can be approved.';
            return 'This operation is no longer waiting for this approval.';
        }
        if (liveEvidence.value.key !== state.evidence.key) return 'The recovery point changed. Review the new point.';
        if (!confirmed.value) return 'Tick the confirmation for this exact recovery point.';
        return null;
    });

    function resetDialog() {
        state.open = false;
        state.step = state.sent?.status === 'unknown' ? 'unknown' : 'idle';
        state.evidence = null;
        state.confirmedKey = null;
        state.changed = false;
        state.awaitingRefresh = false;
        state.error = null;
    }

    /** Open the review for the operation's current point. Nothing is preconfirmed. */
    function open() {
        if (state.step === 'submitting') return;
        if (state.sent?.status === 'unknown') {
            state.open = true;
            state.step = 'unknown';
            return;
        }
        if (reviewBlock.value !== null) return;
        state.open = true;
        state.step = 'review';
        state.evidence = liveEvidence.value;
        state.confirmedKey = null;
        state.changed = false;
        state.awaitingRefresh = false;
        state.error = null;
        state.notice = null;
        refusedKey = null;
    }

    function close() {
        if (state.step === 'submitting') return;
        resetDialog();
    }

    /** Bind (or clear) the explicit confirmation to exactly the evidence on screen. */
    function confirm(value: boolean) {
        if (state.step !== 'review' || !state.evidence) return;
        state.confirmedKey = value ? state.evidence.key : null;
    }

    /** Readback rules, shared by the poller and the explicit check. Returns true when the sent approval is settled. */
    function settleSent(op: Operation): boolean {
        const sent = state.sent;
        if (!sent || !isThisEmergency(op)) return false;
        const r = readRecoveryPoint(op);
        if (r.kind === 'ok' && r.point.id === sent.pointId && r.point.approvedAt) {
            state.sent = null;
            state.notice = null;
            emit('applied');
            return true;
        }
        if (!isLiveEmergency(op)) {
            state.sent = null;
            state.notice = { title: 'The operation is no longer waiting for approval.', message: 'See its state and actions below.', transient: false };
            return true;
        }
        if (r.kind === 'ok' && r.point.id !== sent.pointId) {
            state.sent = null;
            state.notice = {
                title: 'The recovery point changed.',
                message: 'The approval you sent was for an earlier point and does not apply. Review the new point.',
                transient: false
            };
            return true;
        }
        if (r.kind === 'invalid') {
            state.sent = null;
            state.notice = { title: 'The recorded recovery point could not be read.', message: 'Your earlier approval cannot be confirmed from it.', transient: false };
            return true;
        }
        return false;
    }

    function sync(op: Operation | null, stale: boolean) {
        // A read for another operation (or a non-Emergency one) is never approval evidence.
        state.live = isThisEmergency(op) ? op : null;
        state.stale = stale;
        if (!op) return;
        if (state.sent && state.step !== 'submitting' && settleSent(op) && state.step === 'unknown') resetDialog();
        if (state.open && state.step === 'review' && state.evidence) {
            const fresh = liveEvidence.value;
            // After a stale-evidence refusal, only a read that shows different evidence than the refused one counts:
            // a read already in flight before the refusal must not reopen confirmation of the same evidence.
            if (fresh && fresh.key !== state.evidence.key && fresh.key !== refusedKey) {
                // Show the new point. The old confirmation is bound to the old key, so it no longer counts.
                state.evidence = fresh;
                state.changed = true;
                state.confirmedKey = null;
                state.awaitingRefresh = false;
                refusedKey = null;
            }
        }
    }

    /** The single conditional POST, only from an explicit click. Never retried: an unknown outcome is read back. */
    async function approve(): Promise<Operation | null> {
        if (sending || approveBlock.value !== null || !state.evidence) return null;
        sending = true;
        const ev = state.evidence;
        state.step = 'submitting';
        state.error = null;
        state.sent = { pointId: ev.point.id, revision: ev.revision, status: 'unknown' };
        try {
            const result = await transport().approveRecoveryPoint(namespace, name, ev.operationId, {
                ifMatch: ev.revision,
                body: { recoveryPointId: ev.point.id }
            });
            const r = readRecoveryPoint(result.operation);
            if (!isThisEmergency(result.operation) || ev.operationId !== operationId || r.kind !== 'ok' || r.point.id !== ev.point.id) {
                // The answer does not describe the point that was approved: do not trust it, read back instead.
                state.step = 'unknown';
                state.error = { title: 'The response did not describe the approved recovery point.', message: 'Reading the operation back.', transient: true };
                return null;
            }
            state.sent = { pointId: ev.point.id, revision: ev.revision, status: 'accepted' };
            resetDialog();
            state.refreshRequests++;
            emit('accepted');
            // The controller may already report it applied.
            settleSent(result.operation);
            return result.operation;
        } catch (e) {
            const err = e instanceof ApiError ? e : new ApiError('malformed', 'Unexpected failure.');
            if (isDefinitiveRefusal(err)) {
                // Nothing was written. Show why, read again, and require a new confirmation of whatever is current.
                state.sent = null;
                state.step = 'review';
                state.error = describeError(err);
                state.confirmedKey = null;
                if (err.status === 401) {
                    notifyUnauthorized();
                    resetDialog();
                } else {
                    // Stale or wrong evidence: nothing can be confirmed until a read shows different evidence.
                    if (err.status === 412 || err.status === 428 || err.problem?.code === 'recovery-point-mismatch') {
                        state.changed = true;
                        state.awaitingRefresh = true;
                        refusedKey = ev.key;
                    }
                    if (err.status !== 403) state.refreshRequests++;
                }
                return null;
            }
            state.step = 'unknown';
            state.error = describeError(err);
            return null;
        } finally {
            sending = false;
            if (state.step === 'unknown' && state.sent) void check();
        }
    }

    /** Read the operation back after an unknown outcome. A read, safe to repeat. */
    async function check(): Promise<void> {
        const sent = state.sent;
        if (!sent || checking || sending) return;
        checking = true;
        state.lookup = 'checking';
        state.lookupError = null;
        state.refreshRequests++;
        try {
            const op = await transport().getOperation(namespace, name, operationId);
            if (state.sent !== sent) return;
            if (!isThisEmergency(op)) {
                state.lookup = 'failed';
                state.lookupError = { title: 'The read did not describe this operation.', message: 'It was ignored. Check again.', transient: true };
                return;
            }
            state.live = op;
            if (settleSent(op)) {
                state.lookup = 'idle';
                if (state.step === 'unknown') resetDialog();
                return;
            }
            // Same point, still pending: the approval may not have landed. Never re-send on our own.
            state.lookup = 'not-applied';
        } catch (e) {
            if (state.sent !== sent) return;
            const err = e instanceof ApiError ? e : new ApiError('malformed', 'Unexpected failure.');
            if (err.status === 401) notifyUnauthorized();
            state.lookup = 'failed';
            state.lookupError = describeError(err);
        } finally {
            checking = false;
        }
    }

    /**
     * After a readback shows the same point still pending, the operator may start over: a fresh review of the
     * current point with a new explicit confirmation. Approval of the same point is idempotent on the server.
     */
    function reviewAgain() {
        if (state.step !== 'unknown' || state.lookup !== 'not-applied') return;
        state.sent = null;
        state.lookup = 'idle';
        resetDialog();
        open();
    }

    function dismissUnknown() {
        if (state.step === 'submitting') return;
        state.sent = null;
        state.lookup = 'idle';
        state.lookupError = null;
        resetDialog();
    }

    return { state, confirmed, reviewBlock, approveBlock, liveEvidence, open, close, confirm, sync, approve, check, reviewAgain, dismissUnknown, on };
}

export type RecoveryApproval = ReturnType<typeof createRecoveryApproval>;

// One controller per operation for the life of the page, so an approval in flight survives navigation.
const registry = new Map<string, RecoveryApproval>();

export function useRecoveryApproval(namespace: string, name: string, operationId: string): RecoveryApproval {
    const key = `${namespace}/${name}/${operationId}`;
    let a = registry.get(key);
    if (!a) {
        a = createRecoveryApproval(namespace, name, operationId);
        registry.set(key, a);
    }
    return a;
}

export function resetRecoveryApprovalsForTests() {
    registry.clear();
}
