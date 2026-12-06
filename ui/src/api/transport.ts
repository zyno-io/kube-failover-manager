import type { Operation, OperationPage, OperationRequest, Service, ServiceList, Session } from './types';

export interface ReadOptions {
    signal?: AbortSignal;
}

export interface SubmitResult {
    /** 202 means newly recorded; 200 is a readback of an operation already recorded under this request ID. */
    status: 200 | 202;
    operation: Operation;
    location?: string;
}

/**
 * Everything the console does over HTTP. The generated-client implementation talks to the
 * relative `/api/v1` API; the demo implementation (demo builds only) returns the same DTOs
 * from memory. Rejections are always `ApiError`.
 */
export interface ConsoleTransport {
    readonly demo: boolean;
    getSession(o?: ReadOptions): Promise<Session>;
    /** Navigate to the identity provider. Never resolves with data; the page is replaced. */
    startSignIn(returnTo: string): Promise<void>;
    signOut(): Promise<void>;
    listServices(o?: ReadOptions): Promise<ServiceList>;
    getService(namespace: string, name: string, o?: ReadOptions): Promise<Service>;
    listOperations(namespace: string, name: string, query: { cursor?: string; limit?: number }, o?: ReadOptions): Promise<OperationPage>;
    getOperation(namespace: string, name: string, operationId: string, o?: ReadOptions): Promise<Operation>;
    /** A single conditional write. Callers must never invoke this again without an explicit user action. */
    submitOperation(namespace: string, name: string, args: { ifMatch: string; body: OperationRequest }, o?: ReadOptions): Promise<SubmitResult>;
}
