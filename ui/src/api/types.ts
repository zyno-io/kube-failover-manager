// Every DTO comes from the client generated from api/console/openapi.yaml (`npm run codegen`).
// This file only re-exports them and names a few of their nested enum types.
import type { Action, ActionContainer, Capability, Operation, Problem, Service, Session } from '@/openapi-client-generated';

export type {
    Action,
    ActionContainer,
    ActionJob,
    ActionLogs,
    ActionPod,
    Capability,
    Operation,
    OperationPage,
    OperationRequest,
    Phase,
    Problem,
    Readiness,
    RecoveryApprovalRequest,
    RecoveryPoint,
    RequestMode,
    Service,
    ServiceList,
    Session,
    Site,
    SiteObservation
} from '@/openapi-client-generated';

export type ProblemCode = Problem['code'];
export type ServiceState = Service['state'];
export type Publication = Service['publication'];
export type OperationState = Operation['state'];
export type OperationMode = Operation['mode'];
export type ActionState = Action['state'];
export type ContainerState = ActionContainer['state'];
export type CapabilityReason = NonNullable<Capability['reason']>;
export type Role = Session['user']['role'];
