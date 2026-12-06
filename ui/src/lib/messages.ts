import type { ApiError } from '@/api/errors';
import type { ProblemCode } from '@/api/types';

export interface ErrorDescription {
    title: string;
    message: string;
    /** True when trying the same read again later might succeed. */
    transient: boolean;
}

const BY_CODE: Record<ProblemCode, { title: string; message: string; transient: boolean }> = {
    'invalid-request': { title: 'The request was not valid.', message: 'Nothing was changed.', transient: false },
    'logs-unavailable': { title: 'Container logs are not available yet.', message: 'The container may not have started, or it was replaced.', transient: true },
    'session-expired': { title: 'Your session ended.', message: 'Sign in again to continue.', transient: false },
    forbidden: { title: 'Not permitted.', message: 'Your role or the request origin is not allowed to do this. Nothing was changed.', transient: false },
    'not-found': { title: 'Not found.', message: 'It does not exist, or it is outside your authorized inventory.', transient: false },
    busy: { title: 'Another operation is pending.', message: 'Only one operation can hold a service at a time. Nothing was changed.', transient: false },
    'target-unavailable': { title: 'That target is not available.', message: 'The service is not eligible for this target and mode right now. Nothing was changed.', transient: false },
    'request-id-conflict': { title: 'That request ID was already used for a different request.', message: 'Nothing new was recorded.', transient: false },
    'stale-revision': { title: 'The service changed after you reviewed it.', message: 'Nothing was submitted.', transient: false },
    'confirmation-required': { title: 'A confirmed revision is required.', message: 'Nothing was submitted.', transient: false },
    'coordinator-unavailable': { title: 'The coordinator could not read authoritative state.', message: 'Try again in a moment.', transient: true },
    'recovery-point-mismatch': { title: 'The recovery point changed after you reviewed it.', message: 'Nothing was approved. Review the new recovery point.', transient: false },
    'recovery-point-invalid': { title: 'The recorded recovery point could not be read.', message: 'Nothing was approved.', transient: false },
    'not-awaiting-approval': { title: 'This operation is not waiting for a recovery-point approval.', message: 'Nothing was approved.', transient: false }
};

/** Plain-language description of a failed request. Server detail is appended when it provides one. */
export function describeError(err: ApiError): ErrorDescription {
    if (err.kind === 'network') {
        return { title: 'The console could not be reached.', message: 'Check your connection. Data on screen may be out of date.', transient: true };
    }
    if (err.kind === 'malformed') {
        return { title: 'The console sent a response this page cannot read.', message: err.message, transient: true };
    }
    if (err.kind === 'aborted') {
        return { title: 'The request was cancelled.', message: '', transient: true };
    }
    const known = err.problem ? BY_CODE[err.problem.code] : undefined;
    if (known) {
        const detail = err.problem?.detail?.trim();
        return { ...known, message: detail ? `${known.message} ${detail}` : known.message };
    }
    const transient = err.status !== null && err.status >= 500;
    return {
        title: transient ? 'The console is having trouble.' : `The console refused the request (${err.status}).`,
        message: err.problem?.detail ?? err.message,
        transient
    };
}
