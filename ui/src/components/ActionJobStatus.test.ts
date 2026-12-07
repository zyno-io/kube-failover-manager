// @vitest-environment happy-dom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { setTransportForTests } from '@/api';
import { ApiError } from '@/api/errors';
import type { ConsoleTransport } from '@/api/transport';
import type { Action, ActionContainer, ActionJob, ActionLogs } from '@/api/types';
import { auth } from '@/composables/auth';
import { setNowForTests } from '@/composables/useNow';
import { LOG_POLL_MS } from '@/lib/jobs';

import ActionJobStatus from './ActionJobStatus.vue';

interface Read {
    target: { pod: string; container: string };
    signal: AbortSignal;
    resolve(text: string): void;
    reject(err: ApiError): void;
}

/** A log transport whose reads stay pending until the test answers them, recording each read's abort signal. */
function fakeLogs() {
    const reads: Read[] = [];
    const readActionLogs = vi.fn((_ns: string, _n: string, _op: string, _a: string, target: Read['target'], o?: { signal?: AbortSignal }) => {
        return new Promise<ActionLogs>((resolve, reject) => {
            const signal = o!.signal!;
            signal.addEventListener('abort', () => reject(new ApiError('aborted', 'The request was cancelled.')), { once: true });
            reads.push({ target, signal, resolve: text => resolve({ text }), reject });
        });
    });
    setTransportForTests({ demo: true, readActionLogs } as unknown as ConsoleTransport);
    return { reads, readActionLogs };
}

const container = (over: Partial<ActionContainer> = {}): ActionContainer => ({ name: 'restore', image: 'registry.example/restore:2.10', state: 'Running', ready: true, restartCount: 0, ...over });
const job = (containers: ActionContainer[] = [container()], pod = 'restore-abc12'): ActionJob => ({
    name: 'restore-1234',
    grafanaLogsUrl: 'https://grafana.example/explore?left=%7B%7D',
    pods: [{ name: pod, phase: 'Running', containers }]
});
const action: Action = { id: 'step-1', label: 'Restore the snapshot', phase: 'ExecutingPreActions', state: 'Running', startedAt: '2026-12-06T11:59:00Z' };

let wrapper: VueWrapper | null = null;
function render(props: Partial<{ job: ActionJob; action: Action; namespace: string; name: string }> = {}) {
    wrapper = mount(ActionJobStatus, { props: { job: job(), action, operationId: 'op-1', namespace: 'messaging', name: 'jetstream', ...props }, attachTo: document.body });
    return wrapper;
}
const toggle = () => wrapper!.get('[data-testid="log-toggle"]');

beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
    setNowForTests(Date.now());
    auth.session = { user: { displayName: 'Op', role: 'Operator' }, environment: 'Test', coordinatorClusterId: 'c' };
    auth.status = 'signed-in';
});

afterEach(() => {
    wrapper?.unmount();
    wrapper = null;
    setTransportForTests(null);
    auth.session = null;
    auth.status = 'loading';
    vi.useRealTimers();
});

describe('ActionJobStatus', () => {
    it('shows the pod, container image and image pull state without reading logs', async () => {
        const { readActionLogs } = fakeLogs();
        render({ job: job([container({ state: 'Waiting', reason: 'ImagePullBackOff', ready: false })]) });
        const text = wrapper!.text();
        expect(text).toContain('restore-1234');
        expect(text).toContain('restore-abc12');
        expect(text).toContain('registry.example/restore:2.10');
        expect(text).toContain('ImagePullBackOff');
        expect(text).toMatch(/waiting before it tries again/);
        expect(wrapper!.get('[data-testid="grafana-link"]').attributes()).toMatchObject({ href: 'https://grafana.example/explore?left=%7B%7D', target: '_blank', rel: 'noopener noreferrer' });
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 3);
        expect(readActionLogs).not.toHaveBeenCalled();
    });

    it('reads only while the panel is open, follows on a schedule, and aborts the read in flight on close', async () => {
        const { reads, readActionLogs } = fakeLogs();
        render();
        expect(toggle().attributes('aria-expanded')).toBe('false');

        await toggle().trigger('click');
        expect(toggle().attributes('aria-expanded')).toBe('true');
        expect(readActionLogs).toHaveBeenCalledTimes(1);
        expect(readActionLogs.mock.calls[0]!.slice(0, 5)).toEqual(['messaging', 'jetstream', 'op-1', 'step-1', { pod: 'restore-abc12', container: 'restore' }]);
        reads[0]!.resolve('2026-12-06T11:59:58Z Restoring stream ORDERS\n');
        await flushPromises();
        expect(wrapper!.get('[data-testid="log-text"]').text()).toContain('Restoring stream ORDERS');

        await vi.advanceTimersByTimeAsync(LOG_POLL_MS);
        expect(readActionLogs).toHaveBeenCalledTimes(2);
        const inFlight = reads[1]!;

        await toggle().trigger('click');
        expect(inFlight.signal.aborted).toBe(true);
        expect(wrapper!.find('[data-testid="log-panel"]').exists()).toBe(false);
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 5);
        expect(readActionLogs).toHaveBeenCalledTimes(2);
    });

    it('renders log output as plain text, never as HTML', async () => {
        const { reads } = fakeLogs();
        render();
        await toggle().trigger('click');
        reads[0]!.resolve('<img src=x onerror="window.__pwned=1"><b>bold</b>\n');
        await flushPromises();
        const pre = wrapper!.get('[data-testid="log-text"]');
        expect(pre.element.querySelector('img, b')).toBeNull();
        expect(pre.text()).toContain('<img src=x onerror="window.__pwned=1"><b>bold</b>');
    });

    it('stops reading when the pod disappears and says so', async () => {
        const { reads, readActionLogs } = fakeLogs();
        render();
        await toggle().trigger('click');
        const inFlight = reads[0]!;
        await wrapper!.setProps({ job: { ...job(), pods: [] } });
        expect(inFlight.signal.aborted).toBe(true);
        expect(wrapper!.find('[data-testid="log-panel"]').exists()).toBe(false);
        expect(wrapper!.get('[data-testid="logs-stopped"]').text()).toMatch(/restore-abc12 was removed/);
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 5);
        expect(readActionLogs).toHaveBeenCalledTimes(1);
    });

    it('aborts and stops when the page is left', async () => {
        const { reads, readActionLogs } = fakeLogs();
        render();
        await toggle().trigger('click');
        wrapper!.unmount();
        wrapper = null;
        expect(reads[0]!.signal.aborted).toBe(true);
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 5);
        expect(readActionLogs).toHaveBeenCalledTimes(1);
    });

    it('waits for a container that has not started, then reads once it runs', async () => {
        const { reads, readActionLogs } = fakeLogs();
        render({ job: job([container({ state: 'Waiting', reason: 'ContainerCreating', ready: false })]) });
        await toggle().trigger('click');
        expect(wrapper!.get('[data-testid="log-status"]').text()).toMatch(/has not started \(ContainerCreating\)/);
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 2);
        expect(readActionLogs).not.toHaveBeenCalled();

        await wrapper!.setProps({ job: job() });
        expect(readActionLogs).toHaveBeenCalledTimes(1);
        reads[0]!.resolve('');
        await flushPromises();
        expect(wrapper!.text()).toContain('No output yet.');
    });

    it('reads a container that goes straight from waiting to finished exactly once', async () => {
        const { reads, readActionLogs } = fakeLogs();
        render({ job: job([container({ state: 'Unknown', ready: false })]) });
        await toggle().trigger('click');
        expect(wrapper!.get('[data-testid="log-status"]').text()).toMatch(/has not started \(Unknown\)/);
        await wrapper!.setProps({ job: job([container({ state: 'Terminated', reason: 'Completed', ready: false })]) });
        expect(readActionLogs).toHaveBeenCalledTimes(1);
        reads[0]!.resolve('done\n');
        await flushPromises();
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 5);
        expect(readActionLogs).toHaveBeenCalledTimes(1);
        expect(reads[0]!.signal.aborted).toBe(false);
    });

    it('reads a finished container once more, then stops following it', async () => {
        const { reads, readActionLogs } = fakeLogs();
        render();
        await toggle().trigger('click');
        reads[0]!.resolve('partial\n');
        await flushPromises();

        await wrapper!.setProps({ job: job([container({ state: 'Terminated', reason: 'Completed', ready: false })]) });
        expect(readActionLogs).toHaveBeenCalledTimes(2);
        reads[1]!.resolve('partial\nfinal\n');
        await flushPromises();
        expect(wrapper!.get('[data-testid="log-text"]').text()).toContain('final');
        expect(wrapper!.get('[data-testid="log-status"]').text()).toMatch(/final output/);
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 5);
        expect(readActionLogs).toHaveBeenCalledTimes(2);
    });

    it('stops after the server reports the pod gone', async () => {
        const { reads, readActionLogs } = fakeLogs();
        render();
        await toggle().trigger('click');
        reads[0]!.reject(new ApiError('http', 'Not found', 404, { title: 'Not found', status: 404, code: 'not-found' }));
        await flushPromises();
        expect(wrapper!.get('[data-testid="log-status"]').text()).toMatch(/Live logs stopped/);
        await vi.advanceTimersByTimeAsync(LOG_POLL_MS * 20);
        expect(readActionLogs).toHaveBeenCalledTimes(1);
    });

    it('offers no log control to a viewer, an action without an ID, or a page without a service address', () => {
        fakeLogs();
        auth.session = { user: { displayName: 'V', role: 'Viewer' }, environment: 'Test', coordinatorClusterId: 'c' };
        render();
        expect(wrapper!.find('[data-testid="log-toggle"]').exists()).toBe(false);
        expect(wrapper!.text()).toContain('Operators only');
        wrapper!.unmount();

        auth.session = { user: { displayName: 'Op', role: 'Operator' }, environment: 'Test', coordinatorClusterId: 'c' };
        const older: Action = { ...action };
        delete older.id;
        render({ action: older });
        expect(wrapper!.find('[data-testid="log-toggle"]').exists()).toBe(false);
        wrapper!.unmount();

        render({ namespace: undefined, name: undefined });
        expect(wrapper!.find('[data-testid="log-toggle"]').exists()).toBe(false);
    });

    it('points a finished Job without pods at Grafana and refuses non-http links', () => {
        fakeLogs();
        render({ job: { name: 'restore-1234', grafanaLogsUrl: 'https://grafana.example/x' }, action: { ...action, state: 'Succeeded' } });
        expect(wrapper!.get('[data-testid="no-pods"]').text()).toMatch(/Check Grafana for retained output/);
        wrapper!.unmount();

        render({ job: { name: 'restore-1234', grafanaLogsUrl: 'javascript:alert(1)' }, action: { ...action, state: 'Succeeded' } });
        expect(wrapper!.find('[data-testid="grafana-link"]').exists()).toBe(false);
    });
});
