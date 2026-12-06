import type { Problem } from './types';

/**
 * - `http`: the server answered with an error status.
 * - `network`: no response arrived, so the outcome of a write is unknown.
 * - `malformed`: a response arrived but could not be read as the documented DTO.
 * - `aborted`: the caller cancelled or superseded the request.
 */
export type ApiErrorKind = 'http' | 'network' | 'malformed' | 'aborted';

export class ApiError extends Error {
    constructor(
        readonly kind: ApiErrorKind,
        message: string,
        readonly status: number | null = null,
        readonly problem: Problem | null = null
    ) {
        super(message);
        this.name = 'ApiError';
    }
}

/**
 * Statuses that prove the server refused the write without recording it. Anything else that fails
 * a POST (no response, 5xx including 503, unreadable body) leaves the outcome unknown.
 */
const DEFINITIVE_REFUSALS = new Set([400, 401, 403, 404, 409, 412, 428]);

export function isDefinitiveRefusal(err: ApiError): boolean {
    return err.kind === 'http' && err.status !== null && DEFINITIVE_REFUSALS.has(err.status);
}

export function isProblem(value: unknown): value is Problem {
    return !!value && typeof value === 'object' && typeof (value as Problem).code === 'string' && typeof (value as Problem).title === 'string';
}

export function malformed(what: string): ApiError {
    return new ApiError('malformed', `The server's ${what} response was not in the documented format.`);
}
