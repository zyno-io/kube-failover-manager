import { computed, effectScope, watch } from 'vue';

import { transport } from '@/api';
import type { ApiError } from '@/api/errors';
import type { Session } from '@/api/types';
import { safeReturnPath } from '@/lib/format';

import { auth } from './auth';
import { type Poller, usePoller } from './usePoller';

const SESSION_POLL_MS = 60_000;

const scope = effectScope(true);
let poller: Poller<Session> | null = null;

/** Load the session once at start-up, then keep it fresh. Authorization is re-checked by the server on every request. */
export function startSession() {
    if (poller) return;
    scope.run(() => {
        poller = usePoller<Session>({
            fetch: signal => transport().getSession({ signal }),
            interval: () => SESSION_POLL_MS,
            onData: session => {
                auth.session = session;
                auth.status = 'signed-in';
                auth.reason = null;
                auth.error = null;
            }
        });
        watch(poller.error, (err: ApiError | null) => {
            auth.error = err;
            // Before the first session arrives, anything but a 401 means the console itself is unavailable.
            if (err && auth.session === null && auth.status !== 'signed-out') auth.status = 'unavailable';
        });
    });
}

export function retrySession() {
    return poller?.refresh();
}

/** Begin sign-in. Real builds navigate away to the identity provider; the demo transport signs in locally. */
export async function signIn(returnTo: string) {
    await transport().startSignIn(safeReturnPath(returnTo));
    auth.status = 'loading';
    await poller?.refresh();
}

/** One sign-out POST. Returns an error description only when the server refused for a reason other than "already signed out". */
export async function signOut(): Promise<ApiError | null> {
    try {
        await transport().signOut();
    } catch (e) {
        const err = e as ApiError;
        if (err.status !== 401) return err;
    }
    poller?.pause();
    auth.session = null;
    auth.reason = 'signed-out';
    auth.status = 'signed-out';
    return null;
}

export function useSessionInfo() {
    return {
        auth,
        role: computed(() => auth.session?.user.role ?? null),
        isOperator: computed(() => auth.session?.user.role === 'Operator'),
        environment: computed(() => auth.session?.environment ?? null),
        coordinator: computed(() => auth.session?.coordinatorClusterId ?? null)
    };
}
