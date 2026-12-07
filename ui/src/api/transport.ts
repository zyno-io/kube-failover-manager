import type { ActionLogs, Operation, OperationPage, OperationRequest, RecoveryApprovalRequest, Service, ServiceList, Session } from './types';

/** Which container of an action's Job pod to read. */
export interface ActionLogTarget {
    pod: string;
    container: string;
}

export interface ReadOptions {
    signal?: AbortSignal;
}

export interface SubmitResult {
    /** 202 means newly recorded; 200 is a readback of an operation already recorded under this request ID. */
    status: 200 | 202;
    operation: Operation;
    location?: string;
}

export interface ApprovalResult {
    /**
     * 202: the approval was recorded on the profile. 200: this exact point was already approved. Neither means the
     * controller applied it; `operation.emergencyRecovery.approvedAt` reports that.
     */
    status: 200 | 202;
    operation: Operation;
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
    /** The FailoverService configuration (no runtime state) as YAML text, read on demand by Operators. Never parsed or edited here. */
    getServiceYaml(namespace: string, name: string, o?: ReadOptions): Promise<{ yaml: string }>;
    listOperations(namespace: string, name: string, query: { cursor?: string; limit?: number }, o?: ReadOptions): Promise<OperationPage>;
    getOperation(namespace: string, name: string, operationId: string, o?: ReadOptions): Promise<Operation>;
    /** A bounded snapshot of the latest output of one container in an action's Job pod. A read only; callers re-read to follow. */
    readActionLogs(namespace: string, name: string, operationId: string, actionId: string, target: ActionLogTarget, o?: ReadOptions): Promise<ActionLogs>;
    /** A single conditional write. Callers must never invoke this again without an explicit user action. */
    submitOperation(namespace: string, name: string, args: { ifMatch: string; body: OperationRequest }, o?: ReadOptions): Promise<SubmitResult>;
    /** A single conditional write of an exact recovery-point approval. Never retried without a fresh read and confirmation. */
    approveRecoveryPoint(
        namespace: string,
        name: string,
        operationId: string,
        args: { ifMatch: string; body: RecoveryApprovalRequest },
        o?: ReadOptions
    ): Promise<ApprovalResult>;
}
