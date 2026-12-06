import { describe, expect, it } from 'vitest';

import { ApiError } from '@/api/errors';
import type { ActionContainer, ActionJob } from '@/api/types';

import { containerBadge, containerFacts, containerHint, hasStarted, isImagePullFailure, jobPods, logErrorText, safeHttpUrl } from './jobs';

const c = (over: Partial<ActionContainer>): ActionContainer => ({ name: 'restore', image: 'registry.example/restore:1', state: 'Running', ready: true, restartCount: 0, ...over });

describe('job container state', () => {
    it('names the Kubernetes waiting reason and marks image pull failures as danger', () => {
        expect(containerBadge(c({ state: 'Waiting', reason: 'ContainerCreating' }))).toMatchObject({ label: 'ContainerCreating', tone: 'info' });
        expect(containerBadge(c({ state: 'Waiting', reason: 'ErrImagePull' }))).toMatchObject({ label: 'ErrImagePull', tone: 'danger' });
        expect(containerBadge(c({ state: 'Waiting', reason: 'ImagePullBackOff' }))).toMatchObject({ label: 'ImagePullBackOff', tone: 'danger' });
        expect(containerBadge(c({ state: 'Waiting', reason: 'CrashLoopBackOff', restartCount: 3 }))).toMatchObject({ tone: 'danger' });
        expect(containerBadge(c({ state: 'Waiting', reason: 'SomethingNew' }))).toMatchObject({ label: 'SomethingNew', tone: 'warning' });
        expect(containerBadge(c({ state: 'Waiting' }))).toMatchObject({ label: 'Waiting', tone: 'info' });
        expect(isImagePullFailure(c({ state: 'Waiting', reason: 'ImagePullBackOff' }))).toBe(true);
        expect(isImagePullFailure(c({ state: 'Waiting', reason: 'ContainerCreating' }))).toBe(false);
    });

    it('separates a completed container from one that exited with an error', () => {
        expect(containerBadge(c({ state: 'Terminated', reason: 'Completed', ready: false }))).toMatchObject({ label: 'Completed', tone: 'success' });
        expect(containerBadge(c({ state: 'Terminated', reason: 'Error', ready: false }))).toMatchObject({ label: 'Error', tone: 'danger' });
        expect(containerBadge(c({ state: 'Unknown' }))).toMatchObject({ tone: 'warning' });
    });

    it('explains image pull failures and start-up in plain language', () => {
        expect(containerHint(c({ state: 'Waiting', reason: 'ErrImagePull' }))?.text).toMatch(/could not pull this image/);
        expect(containerHint(c({ state: 'Waiting', reason: 'ImagePullBackOff' }))?.text).toMatch(/waiting before it tries again/);
        expect(containerHint(c({ state: 'Waiting', reason: 'ContainerCreating' }))?.tone).toBe('info');
        expect(containerHint(c({ state: 'Running' }))).toBeNull();
        expect(containerFacts(c({ state: 'Running', ready: false, restartCount: 2 }))).toBe('Not ready · 2 restarts');
        expect(containerFacts(c({ state: 'Terminated', reason: 'Completed', ready: false }))).toBe('');
    });

    it('treats a never-started container as having no logs, and a restarted one as having its previous output', () => {
        expect(hasStarted(c({ state: 'Waiting', reason: 'ImagePullBackOff' }))).toBe(false);
        expect(hasStarted(c({ state: 'Waiting', reason: 'CrashLoopBackOff', restartCount: 1 }))).toBe(true);
        expect(hasStarted(c({ state: 'Running' }))).toBe(true);
        expect(hasStarted(c({ state: 'Terminated', reason: 'Completed' }))).toBe(true);
        expect(hasStarted(c({ state: 'Unknown' }))).toBe(false);
    });
});

describe('job helpers', () => {
    it('drops pod and container entries the UI cannot render instead of failing the operation', () => {
        const job = {
            name: 'j',
            pods: [null, { name: 'p1', phase: 'Running', containers: [{ name: 'a', state: 'Running' }, 'junk'] }, { name: 'p2', phase: 'Pending' }]
        } as unknown as ActionJob;
        const pods = jobPods(job);
        expect(pods.map(p => p.name)).toEqual(['p1', 'p2']);
        expect(pods[0]!.containers).toEqual([{ name: 'a', state: 'Running', image: '', restartCount: 0 }]);
        expect(pods[1]!.containers).toEqual([]);
        expect(jobPods({ name: 'j' })).toEqual([]);
    });

    it('follows only http(s) Grafana links', () => {
        expect(safeHttpUrl('https://grafana.example/explore?left=%7B%7D')).toBe('https://grafana.example/explore?left=%7B%7D');
        expect(safeHttpUrl('javascript:alert(1)')).toBeNull();
        expect(safeHttpUrl('not a url')).toBeNull();
        expect(safeHttpUrl(undefined)).toBeNull();
    });

    it('describes log read failures', () => {
        expect(logErrorText(new ApiError('http', 'x', 409, { title: 'x', status: 409, code: 'logs-unavailable' }))).toMatch(/not available yet/);
        expect(logErrorText(new ApiError('http', 'x', 404, { title: 'x', status: 404, code: 'not-found' }))).toMatch(/Live logs stopped/);
        expect(logErrorText(new ApiError('http', 'x', 403, { title: 'x', status: 403, code: 'forbidden' }))).toMatch(/Operator access/);
        expect(logErrorText(new ApiError('network', 'down'))).toMatch(/could not be reached/);
    });
});
