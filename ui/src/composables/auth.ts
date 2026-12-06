import { reactive } from 'vue';

import type { ApiError } from '@/api/errors';
import type { Session } from '@/api/types';

/**
 * Sign-in state shared by every poller. A leaf module on purpose: pollers report a 401 here without
 * importing the session loader (which itself uses a poller).
 */
export const auth = reactive<{
    status: 'loading' | 'signed-in' | 'signed-out' | 'unavailable';
    /** Why the user is signed out: never signed in, session ended mid-use, or deliberate sign-out. */
    reason: 'initial' | 'expired' | 'signed-out' | null;
    session: Session | null;
    error: ApiError | null;
}>({ status: 'loading', reason: null, session: null, error: null });

export function notifyUnauthorized() {
    if (auth.status === 'signed-out') return;
    auth.reason = auth.status === 'signed-in' ? 'expired' : 'initial';
    auth.session = null;
    auth.status = 'signed-out';
}
