import type { ConsoleTransport } from './transport';

export const isDemo: boolean = __KFM_DEMO__;

let current: ConsoleTransport | null = null;

/**
 * Choose the transport once, before the app mounts. Normal builds use the generated client against the
 * relative API and never reference the demo module: `__KFM_DEMO__` is a build-time constant, so the
 * demo import below is removed entirely unless the build was made with `--mode demo`.
 */
export async function initTransport(): Promise<void> {
    if (__KFM_DEMO__) {
        const { demoTransport } = await import('@/demo/transport');
        current = demoTransport;
    } else {
        const { realTransport } = await import('./real');
        current = realTransport;
    }
}

export function transport(): ConsoleTransport {
    if (!current) throw new Error('The API transport has not been initialised.');
    return current;
}

/** Test hook: install a fake transport. */
export function setTransportForTests(t: ConsoleTransport | null) {
    current = t;
}

export { ApiError, isDefinitiveRefusal } from './errors';
export type { ActionLogTarget, ApprovalResult, ConsoleTransport, SubmitResult } from './transport';
