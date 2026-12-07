import { configureOpenApiClient, OpenApiError } from '@zyno-io/openapi-client-codegen';

import { DefaultApi } from '@/openapi-client-generated';
import { client } from '@/openapi-client-generated/client.gen';

import { ApiError, isProblem, malformed } from './errors';
import type { ConsoleTransport, ReadOptions } from './transport';
import type { ActionLogs, Operation, OperationPage, Service, ServiceList, Session } from './types';

// The API is same-origin, so the generated client keeps its default relative base URL and the
// browser sends the HttpOnly session cookie. The browser holds no token. Operating data must
// never come from a cache.
configureOpenApiClient(client, {});
client.setConfig({ cache: 'no-store', credentials: 'same-origin' });

/** Turn whatever the generated client threw into an ApiError. */
export function toApiError(err: unknown): ApiError {
    if (err instanceof ApiError) return err;
    const cause = err instanceof OpenApiError ? (err.cause ?? err) : err;
    if (cause instanceof Error && cause.name === 'AbortError') return new ApiError('aborted', 'The request was cancelled.');
    if (err instanceof OpenApiError) {
        const status = err.response?.status ?? null;
        if (status === null) return new ApiError('network', 'The console could not be reached.');
        if (err.response?.ok) return malformed('success');
        const problem = isProblem(err.body) ? err.body : null;
        return new ApiError('http', problem?.title ?? `The server answered ${status}.`, status, problem);
    }
    if (err instanceof TypeError) return new ApiError('network', 'The console could not be reached.');
    return new ApiError('malformed', err instanceof Error ? err.message : 'Unexpected failure.');
}

async function call<T>(run: () => Promise<{ data: T }>): Promise<T> {
    try {
        const result = await run();
        return result.data;
    } catch (err) {
        throw toApiError(err);
    }
}

const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v);

// The generated client does not validate bodies. These guards only protect the UI from shapes it
// cannot render; they do not restate the DTOs.
function checkOperation(op: unknown): Operation {
    if (!isObject(op) || typeof op.id !== 'string' || typeof op.state !== 'string' || typeof op.target !== 'string' || !Array.isArray(op.actions)) {
        throw malformed('operation');
    }
    return op as unknown as Operation;
}

function checkService(s: unknown): Service {
    if (
        !isObject(s) ||
        typeof s.namespace !== 'string' ||
        typeof s.name !== 'string' ||
        typeof s.revision !== 'string' ||
        typeof s.state !== 'string' ||
        !Array.isArray(s.sites) ||
        !Array.isArray(s.plannedTargets) ||
        (s.emergencyTargets !== undefined && !Array.isArray(s.emergencyTargets))
    ) {
        throw malformed('service');
    }
    return s as unknown as Service;
}

const ACCESS_LOGOUT_PATH = '/cdn-cgi/access/logout';

export const realTransport: ConsoleTransport = {
    demo: false,

    async getSession(o?: ReadOptions) {
        const data = await call(() => DefaultApi.getSession({ signal: o?.signal, throwOnError: true }));
        if (!isObject(data) || !isObject(data.user) || typeof data.environment !== 'string') throw malformed('session');
        return data as Session;
    },

    async startSignIn(returnTo) {
        // A top-level navigation, not a fetch: the server answers 303 to the identity provider.
        // The path is the one documented for startSignIn in the OpenAPI spec.
        window.location.assign(`/api/v1/session/login?returnTo=${encodeURIComponent(returnTo)}`);
        await new Promise<never>(() => undefined);
    },

    async signOut() {
        // The live adapter answers 204 with Location set to the Cloudflare Access logout path. Only that exact
        // relative path is followed, so a missing or different Location can never become an open redirect.
        let location: string | null;
        try {
            const res = await DefaultApi.signOut({ throwOnError: true });
            if (res.response.status !== 204) throw malformed('sign-out');
            location = res.response.headers.get('Location');
        } catch (err) {
            throw toApiError(err);
        }
        if (location !== ACCESS_LOGOUT_PATH) throw malformed('sign-out');
        // A top-level navigation, not a fetch, so Cloudflare Access can expire the application session.
        window.location.assign(ACCESS_LOGOUT_PATH);
        await new Promise<never>(() => undefined);
    },

    async listServices(o) {
        const data = await call(() => DefaultApi.listServices({ signal: o?.signal, throwOnError: true }));
        if (!isObject(data) || !Array.isArray(data.services)) throw malformed('inventory');
        data.services.forEach(checkService);
        return data as ServiceList;
    },

    async getService(namespace, name, o) {
        const data = await call(() => DefaultApi.getService({ path: { namespace, name }, signal: o?.signal, throwOnError: true }));
        return checkService(data);
    },

    async getServiceYaml(namespace, name, o) {
        const data = await call(() => DefaultApi.getServiceYaml({ path: { namespace, name }, signal: o?.signal, throwOnError: true }));
        if (!isObject(data) || typeof data.yaml !== 'string') throw malformed('manifest');
        return { yaml: data.yaml };
    },

    async listOperations(namespace, name, query, o) {
        const data = await call(() => DefaultApi.listOperations({ path: { namespace, name }, query, signal: o?.signal, throwOnError: true }));
        if (!isObject(data) || !Array.isArray(data.operations)) throw malformed('operation history');
        data.operations.forEach(checkOperation);
        return data as OperationPage;
    },

    async getOperation(namespace, name, operationId, o) {
        const data = await call(() => DefaultApi.getOperation({ path: { namespace, name, operationId }, signal: o?.signal, throwOnError: true }));
        return checkOperation(data);
    },

    async readActionLogs(namespace, name, operationId, actionId, target, o) {
        const data = await call(() =>
            DefaultApi.readActionLogs({
                path: { namespace, name, operationId, actionId },
                query: { pod: target.pod, container: target.container },
                signal: o?.signal,
                throwOnError: true
            })
        );
        if (!isObject(data) || typeof data.text !== 'string') throw malformed('action logs');
        return data as ActionLogs;
    },

    async submitOperation(namespace, name, args, o) {
        // One attempt. There is deliberately no retry layer: the caller decides what an unknown outcome means.
        try {
            const res = await DefaultApi.submitOperation({
                path: { namespace, name },
                headers: { 'If-Match': args.ifMatch },
                body: args.body,
                signal: o?.signal,
                throwOnError: true
            });
            const status = res.response.status;
            if (status !== 200 && status !== 202) throw malformed('submission');
            return { status, operation: checkOperation(res.data), location: res.response.headers.get('Location') ?? undefined };
        } catch (err) {
            throw toApiError(err);
        }
    },

    async approveRecoveryPoint(namespace, name, operationId, args, o) {
        // One attempt, like submitOperation. An unknown outcome is read back by the caller, never re-sent here.
        // The recorded point inside the response is checked by the caller, which refuses to treat a malformed or
        // different point as approved.
        try {
            const res = await DefaultApi.approveRecoveryPoint({
                path: { namespace, name, operationId },
                headers: { 'If-Match': args.ifMatch },
                body: args.body,
                signal: o?.signal,
                throwOnError: true
            });
            const status = res.response.status;
            if (status !== 200 && status !== 202) throw malformed('approval');
            return { status, operation: checkOperation(res.data) };
        } catch (err) {
            throw toApiError(err);
        }
    }
};
