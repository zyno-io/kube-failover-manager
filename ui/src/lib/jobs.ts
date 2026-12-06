import type { ApiError } from '@/api/errors';
import type { Action, ActionContainer, ActionJob, ActionPod } from '@/api/types';

import type { Badge, Tone } from './labels';
import { describeError } from './messages';

/** How often an open log panel re-reads a running container's output. */
export const LOG_POLL_MS = 3_000;

/** Waiting reasons that mean Kubernetes cannot fetch the container image. */
const IMAGE_PULL_FAILURES = new Set(['ErrImagePull', 'ImagePullBackOff', 'InvalidImageName', 'ErrImageNeverPull', 'RegistryUnavailable']);
/** Other waiting reasons that mean the container cannot run as configured. */
const START_FAILURES = new Set(['CrashLoopBackOff', 'CreateContainerConfigError', 'CreateContainerError', 'RunContainerError']);
/** Waiting reasons that are normal start-up, not a fault. */
const STARTING = new Set(['ContainerCreating', 'PodInitializing']);

export const isImagePullFailure = (c: ActionContainer): boolean => c.state === 'Waiting' && !!c.reason && IMAGE_PULL_FAILURES.has(c.reason);

function waitingTone(reason: string | undefined): Tone {
    if (!reason || STARTING.has(reason)) return 'info';
    if (IMAGE_PULL_FAILURES.has(reason) || START_FAILURES.has(reason)) return 'danger';
    return 'warning';
}

/** The container's Kubernetes state. Waiting shows its reason, so ContainerCreating and ImagePullBackOff read as themselves. */
export function containerBadge(c: ActionContainer): Badge {
    switch (c.state) {
        case 'Waiting': {
            const tone = waitingTone(c.reason);
            return { label: c.reason || 'Waiting', tone, icon: tone === 'info' ? 'spinner' : tone === 'danger' ? 'alert-circle' : 'clock' };
        }
        case 'Running':
            return { label: 'Running', tone: 'info', icon: 'spinner' };
        case 'Terminated':
            return c.reason === 'Completed' ? { label: 'Completed', tone: 'success', icon: 'check' } : { label: c.reason || 'Terminated', tone: 'danger', icon: 'x' };
        case 'Unknown':
            return { label: 'State unknown', tone: 'warning', icon: 'help' };
        default:
            return { label: String(c.state), tone: 'neutral', icon: 'help' };
    }
}

/** What a waiting or failed container state means for the operator, or null when the badge says enough. */
export function containerHint(c: ActionContainer): { text: string; tone: Tone } | null {
    if (c.state === 'Waiting') {
        switch (c.reason) {
            case 'ContainerCreating':
                return { text: 'Kubernetes is pulling the image or preparing the container. There is no output yet.', tone: 'info' };
            case 'PodInitializing':
                return { text: 'Init containers are still running. There is no output yet.', tone: 'info' };
            case 'ErrImagePull':
                return { text: 'Kubernetes could not pull this image. Check the image name and tag, registry access and pull secret.', tone: 'danger' };
            case 'ImagePullBackOff':
                return { text: 'Pulling this image keeps failing, so Kubernetes is waiting before it tries again. Check the image name and tag, registry access and pull secret.', tone: 'danger' };
            case 'InvalidImageName':
                return { text: 'The image reference is not valid.', tone: 'danger' };
            case 'CrashLoopBackOff':
                return { text: 'The container keeps exiting, so Kubernetes is waiting before it restarts it. Its logs show why.', tone: 'danger' };
            case 'CreateContainerConfigError':
                return { text: 'Kubernetes cannot build the container configuration. A referenced Secret or ConfigMap is often missing.', tone: 'danger' };
            default:
                return null;
        }
    }
    return null;
}

/** "Ready · 2 restarts", or '' when there is nothing to add to the badge. */
export function containerFacts(c: ActionContainer): string {
    const parts: string[] = [];
    if (c.state === 'Running') parts.push(c.ready ? 'Ready' : 'Not ready');
    if (c.restartCount > 0) parts.push(`${c.restartCount} restart${c.restartCount === 1 ? '' : 's'}`);
    return parts.join(' · ');
}

/**
 * Whether the container has output to read. One that has never started has none; a restarted one has its previous
 * run's output. `Unknown` (no status yet, typically an unscheduled pod) counts as not started.
 */
export const hasStarted = (c: ActionContainer): boolean => c.state === 'Running' || c.state === 'Terminated' || c.restartCount > 0;

/** A terminated container's output no longer changes. */
export const isSettled = (c: ActionContainer): boolean => c.state === 'Terminated';

const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v);

function isContainer(v: unknown): v is ActionContainer {
    return isObject(v) && typeof v.name === 'string' && typeof v.state === 'string';
}

/**
 * The Job's pods with their containers, dropping entries the UI cannot render. The operation's own guard does not
 * check these, so a malformed job never hides the rest of the operation (or its recovery approval).
 */
export function jobPods(job: ActionJob): ActionPod[] {
    if (!Array.isArray(job.pods)) return [];
    return job.pods
        .filter((p): p is ActionPod => isObject(p) && typeof p.name === 'string')
        .map(p => ({
            ...p,
            containers: (Array.isArray(p.containers) ? p.containers : []).filter(isContainer).map(c => ({
                ...c,
                image: typeof c.image === 'string' ? c.image : '',
                restartCount: typeof c.restartCount === 'number' ? c.restartCount : 0
            }))
        }));
}

/** A job present on an action, or null for actions that are not Jobs and for older records without one. */
export function actionJob(a: Action): ActionJob | null {
    return isObject(a.job) && typeof a.job.name === 'string' ? a.job : null;
}

/** Only http(s) links are followed, so a malformed server value can never become a script URL. */
export function safeHttpUrl(url: string | undefined): string | null {
    if (!url) return null;
    try {
        const u = new URL(url);
        return u.protocol === 'https:' || u.protocol === 'http:' ? u.href : null;
    } catch {
        return null;
    }
}

/** Plain-language text for a failed log read. */
export function logErrorText(err: ApiError): string {
    if (err.kind === 'http') {
        switch (err.status) {
            case 403:
                return 'Not permitted. Operator access is required for container logs.';
            case 404:
                return 'The pod or container is no longer available, or this operation is no longer active. Live logs stopped.';
            case 409:
                return 'Container logs are not available yet. The container may not have started, or it was replaced. Trying again.';
        }
    }
    const d = describeError(err);
    return [d.title, d.message].filter(Boolean).join(' ');
}
