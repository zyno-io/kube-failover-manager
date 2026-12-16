import type { ActionState, CapabilityReason, OperationMode, OperationState, Phase, Publication, Readiness, ServiceState, Site } from '@/api/types';

export type Tone = 'neutral' | 'success' | 'info' | 'warning' | 'danger' | 'release';
export type IconName =
    | 'check'
    | 'x'
    | 'alert-circle'
    | 'alert-triangle'
    | 'info'
    | 'lock'
    | 'refresh'
    | 'chevron-right'
    | 'chevron-left'
    | 'chevron-down'
    | 'menu'
    | 'sun'
    | 'moon'
    | 'monitor'
    | 'user'
    | 'arrow-right'
    | 'clock'
    | 'spinner'
    | 'circle'
    | 'minus'
    | 'help'
    | 'halt'
    | 'forward'
    | 'eye'
    | 'log-out'
    | 'switch'
    | 'pause'
    | 'code';

export interface Badge {
    label: string;
    tone: Tone;
    icon: IconName;
    /** Plain-language meaning, exposed as visible help text where there is room. */
    hint?: string;
}

// Every badge pairs an icon with text, so no status is communicated by colour alone.

export function serviceStateBadge(state: ServiceState): Badge {
    switch (state) {
        case 'Idle':
            return { label: 'Idle', tone: 'neutral', icon: 'circle', hint: 'No operation is pending. Idle does not by itself prove either site is healthy.' };
        case 'Queued':
            return { label: 'Queued', tone: 'info', icon: 'clock', hint: 'A request is recorded and has not started.' };
        case 'Running':
            return { label: 'Running', tone: 'info', icon: 'spinner', hint: 'A transition is in progress.' };
        case 'Halted':
            return { label: 'Halted', tone: 'danger', icon: 'halt', hint: 'A required check stopped the transition.' };
        case 'Unknown':
            return { label: 'State unknown', tone: 'warning', icon: 'help', hint: 'The coordinator has no verified state for this service.' };
        default:
            return { label: String(state), tone: 'neutral', icon: 'help' };
    }
}

export function operationStateBadge(state: OperationState): Badge {
    switch (state) {
        case 'Queued':
            return { label: 'Queued', tone: 'info', icon: 'clock', hint: 'Recorded; the controller has not started it.' };
        case 'Running':
            return { label: 'Running', tone: 'info', icon: 'spinner' };
        case 'Halted':
            return { label: 'Halted', tone: 'danger', icon: 'halt', hint: 'A required check stopped this operation. It keeps its slot.' };
        case 'Succeeded':
            return { label: 'Succeeded', tone: 'success', icon: 'check' };
        case 'Failed':
            return { label: 'Failed', tone: 'danger', icon: 'x' };
        case 'ForceAdvanced':
            return { label: 'Force advanced', tone: 'warning', icon: 'forward', hint: 'Advanced past a halted check outside this console.' };
        default:
            return { label: String(state), tone: 'neutral', icon: 'help' };
    }
}

export function actionStateBadge(state: ActionState): Badge {
    switch (state) {
        case 'Pending':
            return { label: 'Pending', tone: 'neutral', icon: 'circle' };
        case 'Running':
            return { label: 'Running', tone: 'info', icon: 'spinner' };
        case 'Succeeded':
            return { label: 'Succeeded', tone: 'success', icon: 'check' };
        case 'Failed':
            return { label: 'Failed', tone: 'danger', icon: 'x' };
        case 'Skipped':
            return { label: 'Skipped', tone: 'neutral', icon: 'minus' };
        default:
            return { label: String(state), tone: 'neutral', icon: 'help' };
    }
}

export function readinessBadge(r: Readiness): Badge {
    switch (r) {
        case 'Ready':
            return { label: 'Ready', tone: 'success', icon: 'check' };
        case 'NotReady':
            return { label: 'Not ready', tone: 'danger', icon: 'x' };
        case 'Standby':
            return { label: 'Standby', tone: 'neutral', icon: 'pause', hint: 'Intentionally scaled down. No ready endpoints are expected.' };
        case 'Unknown':
            return { label: 'Unknown', tone: 'warning', icon: 'help', hint: 'No observed evidence.' };
        default:
            return { label: String(r), tone: 'neutral', icon: 'help' };
    }
}

/** The parts of a site observation that decide how its readiness reads. `observedAt` is the last successful check. */
export interface ObservedReadiness {
    readiness: Readiness;
    stale?: boolean;
    message?: string;
}

export const STALE_READINESS_HINT = 'The latest check did not succeed. This is the last result that was read, and it may no longer hold.';

/**
 * Readiness of one site. A stale observation keeps its last result in the label but is never shown in that result's
 * own tone: a last-known "Ready" is a warning, not a green badge.
 */
export function observationBadge(o: ObservedReadiness): Badge {
    const b = readinessBadge(o.readiness);
    if (!o.stale) return b;
    return { label: `Stale: ${b.label.toLowerCase()}`, tone: 'warning', icon: 'clock', hint: STALE_READINESS_HINT };
}

export const isStaleObservation = (o: ObservedReadiness): boolean => o.stale === true;

/** Supplementary text for an observation: the coordinator's message, else what the readiness value means. */
export function observationHint(o: ObservedReadiness): string | undefined {
    const detail = o.message ?? readinessBadge(o.readiness).hint;
    if (!o.stale) return detail;
    return detail ? `${STALE_READINESS_HINT} ${detail}` : STALE_READINESS_HINT;
}

export function modeBadge(mode: OperationMode): Badge {
    switch (mode) {
        case 'Planned':
            return { label: 'Planned', tone: 'neutral', icon: 'switch' };
        case 'Legacy':
            return { label: 'Legacy', tone: 'neutral', icon: 'minus', hint: 'Requested outside the console.' };
        case 'Emergency':
            return { label: 'Emergency', tone: 'danger', icon: 'alert-triangle', hint: 'Fences the source and promotes only after an operator approves the recorded recovery point.' };
        default:
            return { label: String(mode), tone: 'neutral', icon: 'help' };
    }
}

export const siteLabel = (site: Site | string): string => (site === 'Primary' ? 'Primary' : site === 'Failover' ? 'Failover' : String(site));

/** Moving to the standby-side site is a failover; returning to the primary side is a failback. */
export const directionLabel = (target: Site): string => (target === 'Failover' ? 'Failover' : 'Failback');

export const PHASE_ORDER: Phase[] = ['ExecutingPreActions', 'UpdatingResources', 'FlushingConnections', 'ExecutingPostActions'];

export function phaseLabel(phase: Phase | string): string {
    switch (phase) {
        case 'ExecutingPreActions':
            return 'Pre-actions';
        case 'UpdatingResources':
            return 'Updating resources';
        case 'FlushingConnections':
            return 'Flushing connections';
        case 'ExecutingPostActions':
            return 'Post-actions and verification';
        default:
            return String(phase);
    }
}

export function publicationLabel(p: Publication): string {
    switch (p) {
        case 'ExternalName':
            return 'ExternalName (DNS)';
        case 'KubernetesService':
            return 'Kubernetes Service';
        case 'External':
            return 'External publication';
        default:
            return String(p);
    }
}

export function reasonText(reason: CapabilityReason | undefined): string {
    switch (reason) {
        case 'ReadOnly':
            return 'Read-only: your role or this profile does not allow submissions.';
        case 'UnsupportedProfile':
            return 'This profile has no coordinated operations.';
        case 'Busy':
            return 'An operation is already pending or running.';
        case 'NotReady':
            return 'The target site is not reported ready.';
        case 'AlreadyActive':
            return 'The target already serves this service.';
        case 'StateUnverified':
            return 'Current state could not be verified.';
        case 'NotConfigured':
            return 'Emergency failover is not configured for this target.';
        case 'ConfigurationInvalid':
            return 'The emergency Jobs or publishing for this target are not valid.';
        default:
            return 'Not available right now.';
    }
}

export const isActiveOperation = (state: OperationState): boolean => state === 'Queued' || state === 'Running' || state === 'Halted';
export const isInTransition = (state: ServiceState): boolean => state === 'Queued' || state === 'Running';
