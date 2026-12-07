// @vitest-environment happy-dom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils';
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { createMemoryHistory, createRouter } from 'vue-router';

import App from './App.vue';
import { setTransportForTests } from './api';
import { auth } from './composables/auth';
import { retrySession, startSession } from './composables/session';
import { resetRecoveryApprovalsForTests } from './composables/recoveryApproval';
import { resetSwitchoversForTests } from './composables/switchover';
import { uuidFrom } from './demo/data';
import { demoControls, demoTransport, resetDemo } from './demo/transport';
import { routes } from './routes';

// Mounts the real app and router against the demo transport and drives the user-visible flows.

let wrapper: VueWrapper | null = null;

const router = () => createRouter({ history: createMemoryHistory(), routes });

async function settle(ms = 400) {
    await vi.advanceTimersByTimeAsync(ms);
    await flushPromises();
}

async function open(path: string) {
    const r = router();
    wrapper = mount(App, { global: { plugins: [r] }, attachTo: document.body });
    await r.push(path);
    await settle();
    return r;
}

const text = () => document.body.textContent?.replace(/\s+/g, ' ') ?? '';
const button = (label: string | RegExp) => {
    const b = Array.from(document.querySelectorAll('button')).find(x => (typeof label === 'string' ? x.textContent?.includes(label) : label.test(x.textContent ?? '')));
    if (!b) throw new Error(`No button matching ${label}. Page text: ${text().slice(0, 600)}`);
    return b as HTMLButtonElement;
};
const click = async (b: HTMLElement) => {
    b.click();
    await flushPromises();
};
const radio = (mode: 'Planned' | 'Emergency') => {
    const r = document.querySelector<HTMLInputElement>(`[data-testid="mode-choice"] input[value="${mode}"]`);
    if (!r) throw new Error(`No ${mode} mode option. Page text: ${text().slice(0, 600)}`);
    return r;
};
const byTestId = <T extends HTMLElement = HTMLElement>(id: string) => document.querySelector<T>(`[data-testid="${id}"]`);
/** The one modal dialog currently open. */
const openDialog = () => {
    const open = document.querySelectorAll('dialog[open]');
    if (open.length !== 1) throw new Error(`Expected one open dialog, found ${open.length}.`);
    return open[0] as HTMLDialogElement;
};
/** Open the switchover dialog from its trigger beside Refresh. */
const openSwitchover = () => click(byTestId('switchover-open')!);

beforeAll(async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] });
    vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
    setTransportForTests(demoTransport);
    resetDemo();
    startSession();
    await settle();
});

afterAll(() => {
    vi.useRealTimers();
});

afterEach(async () => {
    wrapper?.unmount();
    wrapper = null;
    resetSwitchoversForTests();
    resetRecoveryApprovalsForTests();
    vi.restoreAllMocks();
    sessionStorage.clear();
    resetDemo();
    void retrySession(); // a demo call: it only completes as the fake clock advances
    await settle();
});

/** Navigation loads a lazy view chunk in real time, so wait for it rather than for fake time. */
const routeIs = (r: ReturnType<typeof router>, name: string) => vi.waitFor(() => expect(r.currentRoute.value.name).toBe(name));

describe('console app (demo transport)', () => {
    it('shows the inventory with the environment, the coordinator and every demo service', async () => {
        await open('/');
        for (const label of ['PostgreSQL', 'PXC', 'Redis', 'JetStream', 'SIPbridge', 'RTPbridge']) expect(text()).toContain(label);
        expect(text()).toContain('zc-demo-trusted');
        expect(text()).toContain('Local demo');
        expect(text()).toMatch(/1 service has a halted operation/);
        // Verified and requested are separate columns/labels.
        expect(text()).toContain('Verified serving site');
        expect(text()).toContain('Requested target');
    });

    it('runs a planned failover end to end: one submission, then verified success that persists across navigation', async () => {
        const submit = vi.spyOn(demoTransport, 'submitOperation');
        const r = await open('/services/data/postgresql');
        expect(text()).toContain('Serving state');

        await openSwitchover();
        await click(button('Review failover'));
        // The confirmation replaces the switchover dialog: only one is ever open.
        const dialog = openDialog();
        // PostgreSQL also offers Emergency, so nothing is preselected: the operator picks Planned explicitly.
        expect(dialog.textContent).toContain('Choose a switchover mode');
        expect(button('Choose a mode first').disabled).toBe(true);
        expect(dialog.querySelectorAll('[data-testid="mode-choice"] input[type="radio"]')).toHaveLength(2);
        await click(radio('Planned'));
        expect(dialog.textContent).toContain('Confirm planned switchover');
        expect(dialog.querySelector('[data-testid="emergency-notice"]')).toBeNull();
        expect(dialog.textContent).toContain('PostgreSQL');
        expect(dialog.textContent).toContain('Demo'); // environment
        expect(dialog.textContent).toContain('zc-demo-trusted');
        expect(dialog.textContent).toContain('Verified serving site');
        expect(dialog.textContent).toContain('Requested target');

        // A second click while the first is pending must not send a second request.
        const confirm = button('Switch PostgreSQL to Failover site');
        confirm.click();
        confirm.click();
        await flushPromises();
        expect(button('Submitting').disabled).toBe(true);
        await settle(400);
        expect(submit).toHaveBeenCalledTimes(1);
        expect(submit.mock.calls[0]![2].ifMatch).toMatch(/^"postgresql-r\d+"$/);
        expect(submit.mock.calls[0]![2].body.mode).toBe('Planned');

        // The receipt leads to the operation, still unverified.
        await routeIs(r, 'operation');
        await settle();
        expect(text()).toContain('Recorded, not started.');

        for (let i = 0; i < 30 && !text().includes('Succeeded.'); i++) await settle(2000);
        expect(text()).toContain('The Failover site is the verified serving site at generation 15.');

        // The operation outlives the page that started it.
        await r.push('/services/data/postgresql');
        await settle();
        expect(text()).toContain('Verified serving site');
        expect(text()).toMatch(/Verified serving site: Failover\s*Generation 15/);
        expect(submit).toHaveBeenCalledTimes(1);
    });

    it('answers a stale confirmation by refreshing and requiring reconfirmation, then succeeds', async () => {
        const submit = vi.spyOn(demoTransport, 'submitOperation');
        await open('/services/voice/sipbridge');
        await openSwitchover();
        await click(button('Review failover'));
        await click(button('Switch SIPbridge to Failover site'));
        await settle(400);

        expect(text()).toContain('The service changed after you reviewed it.');
        expect(submit).toHaveBeenCalledTimes(1);
        const ack = document.querySelector<HTMLInputElement>('dialog .ack input')!;
        expect(ack).toBeTruthy();
        // Nothing can be confirmed until the service has been read again, and then only after acknowledging.
        expect(button(/^\s*Switch SIPbridge to Failover site/).disabled).toBe(true);
        await settle(400);
        expect(button(/^\s*Switch SIPbridge to Failover site/).disabled).toBe(true);
        expect(submit).toHaveBeenCalledTimes(1);

        ack.click();
        await flushPromises();
        expect(button(/^\s*Switch SIPbridge to Failover site/).disabled).toBe(false);
        await click(button('Switch SIPbridge to Failover site'));
        await settle(400);
        expect(submit).toHaveBeenCalledTimes(2);
        expect(submit.mock.calls[1]![2].body.requestId).not.toBe(submit.mock.calls[0]![2].body.requestId);
    });

    it('keeps the request ID through an unknown outcome and finds the operation by lookup without re-sending', async () => {
        const submit = vi.spyOn(demoTransport, 'submitOperation');
        const get = vi.spyOn(demoTransport, 'getOperation');
        const r = await open('/services/voice/rtpbridge');
        await openSwitchover();
        await click(button('Review failover'));
        await click(button('Switch RTPbridge to Failover site'));
        await settle(800);

        expect(submit).toHaveBeenCalledTimes(1);
        const id = submit.mock.calls[0]![2].body.requestId;
        expect(get).toHaveBeenCalledWith('voice', 'rtpbridge', id);
        await routeIs(r, 'operation');
        expect(r.currentRoute.value.params.operationId).toBe(id);
        expect(sessionStorage.getItem('kfm:request:demo:voice/rtpbridge')).toBeNull();
    });

    it('halts JetStream at verification and shows the failed step without claiming success', async () => {
        const r = await open('/services/messaging/jetstream');
        // A planned-only profile keeps the simple planned flow: no mode choice, no emergency wording.
        await openSwitchover();
        expect(openDialog().textContent).toContain('Planned switchover');
        expect(openDialog().textContent?.toLowerCase()).not.toContain('emergency');
        expect(byTestId('modes-Failover')).toBeNull();
        await click(button('Review failover'));
        expect(byTestId('mode-fact')).not.toBeNull();
        expect(byTestId('mode-choice')).toBeNull();
        expect(openDialog().textContent).toContain('Confirm planned switchover');
        expect(openDialog().textContent?.toLowerCase()).not.toContain('emergency');
        await click(button('Switch JetStream to Failover site'));
        await settle(400);
        await routeIs(r, 'operation');
        for (let i = 0; i < 30 && !/Halted at post-actions/i.test(text()); i++) await settle(2000);
        expect(text()).toMatch(/Halted at post-actions and verification/i);
        expect(text()).toContain('2 of 5 durable consumers have not resumed.');
        expect(text()).not.toContain('is the verified serving site');
    });

    it('runs an emergency failover that stops for an explicit recovery-point approval, refuses stale evidence, then succeeds', async () => {
        const submit = vi.spyOn(demoTransport, 'submitOperation');
        const approve = vi.spyOn(demoTransport, 'approveRecoveryPoint');
        const r = await open('/services/data/postgresql');
        await openSwitchover();
        expect(openDialog().textContent).toContain('Switchover and emergency failover');
        expect(byTestId('modes-Failover')?.textContent).toContain('Emergency available');

        await click(button('Review failover'));
        await click(radio('Emergency'));
        const dialog = openDialog();
        expect(dialog.textContent).toContain('Confirm emergency failover');
        expect(byTestId('emergency-notice')?.textContent).toContain('Confirming here does not approve the recovery point.');
        await click(button('Start emergency failover of PostgreSQL to Failover site'));
        await settle(400);
        expect(submit).toHaveBeenCalledTimes(1);
        expect(submit.mock.calls[0]![2].body).toMatchObject({ mode: 'Emergency', target: 'Failover' });

        await routeIs(r, 'operation');
        await settle();
        expect(text()).toContain('Recorded, not started.');
        for (let i = 0; i < 20 && !text().includes('Waiting for recovery-point approval.'); i++) await settle(1000);
        expect(byTestId('outcome')?.textContent).toContain('Waiting for recovery-point approval.');
        const firstPoint = byTestId('recovery-id')!.textContent!.trim();
        expect(byTestId('recovery-position')?.textContent).toBe('0/5D3A9F8');
        expect(byTestId('recovery')?.textContent).toContain('Possible data loss');

        // It does not move on without approval.
        await settle(30_000);
        expect(byTestId('outcome')?.textContent).toContain('Waiting for recovery-point approval.');

        // The review shows the exact point, and approval needs its own confirmation.
        await click(button('Review recovery point'));
        const submitApproval = () => byTestId<HTMLButtonElement>('approve-submit')!;
        const ack = () => document.querySelector<HTMLInputElement>('[data-testid="approve-ack"] input')!;
        expect(byTestId('approve-point')?.textContent).toBe(firstPoint);
        expect(byTestId('approve-revision')?.textContent).toBeTruthy();
        expect(byTestId('approve-ack')?.textContent).toContain(`recovery point ${firstPoint} at durable position 0/5D3A9F8`);
        expect(submitApproval().disabled).toBe(true);
        ack().click();
        await flushPromises();
        expect(submitApproval().disabled).toBe(false);

        // Demo scenario: the coordinator re-records the point, so the reviewed evidence is stale. Nothing is approved.
        submitApproval().click();
        submitApproval().click();
        await settle(400);
        await settle(400);
        expect(approve).toHaveBeenCalledTimes(1);
        expect(approve.mock.calls[0]![3].body.recoveryPointId).toBe(firstPoint);
        expect(byTestId('approval-changed')).not.toBeNull();
        const secondPoint = byTestId('approve-point')!.textContent!.trim();
        expect(secondPoint).not.toBe(firstPoint);
        expect(byTestId('approve-position')?.textContent).toBe('0/5D3B120');
        expect(ack().checked).toBe(false);
        expect(submitApproval().disabled).toBe(true);

        ack().click();
        await flushPromises();
        await click(submitApproval());
        await settle(400);
        expect(approve).toHaveBeenCalledTimes(2);
        expect(approve.mock.calls[1]![3].body.recoveryPointId).toBe(secondPoint);
        // An accepted request alone is not shown as completion.
        expect(text()).not.toContain('is the verified serving site');

        for (let i = 0; i < 30 && !text().includes('Succeeded.'); i++) await settle(2000);
        expect(text()).toContain('The Failover site is the verified serving site at generation 15.');
        expect(byTestId('recovery')?.textContent).toContain('Approved');
        expect(submit).toHaveBeenCalledTimes(1);
        expect(approve).toHaveBeenCalledTimes(2);
    });

    it('keeps recovery-point approval unavailable for a viewer and while data is stale', async () => {
        const approve = vi.spyOn(demoTransport, 'approveRecoveryPoint');
        const r = await open('/services/data/postgresql');
        await openSwitchover();
        await click(button('Review failover'));
        await click(radio('Emergency'));
        await click(button('Start emergency failover of PostgreSQL to Failover site'));
        await settle(400);
        await routeIs(r, 'operation');
        for (let i = 0; i < 20 && !text().includes('Waiting for recovery-point approval.'); i++) await settle(1000);
        expect(button('Review recovery point').disabled).toBe(false);

        demoControls.outage = true;
        await settle(12_000);
        expect(text()).toContain('This view may be out of date.');
        expect(button('Review recovery point').disabled).toBe(true);
        expect(text()).toContain('Data is stale. Waiting for a fresh read.');
        demoControls.outage = false;
        await settle(10_000);
        expect(button('Review recovery point').disabled).toBe(false);

        demoControls.role = 'Viewer';
        const refreshing = retrySession();
        await settle();
        await refreshing;
        await settle(2000);
        expect(button('Review recovery point').disabled).toBe(true);
        expect(text()).toContain('Read-only: your account cannot approve recovery points.');
        expect(approve).not.toHaveBeenCalled();
    });

    it('has no retry, abandon, emergency or bypass controls on a planned-only, halted service', async () => {
        await open('/services/data/pxc');
        // A service with a current operation reads it directly after the service and history, so its first render
        // takes more than one demo read: advance the clock until that render replaces the loading block.
        const loading = () => document.querySelector('[role="status"][aria-label="Loading service"]');
        for (let i = 0; i < 10 && loading(); i++) await settle(100);
        expect(loading()).toBeNull();
        expect(text()).toContain('This operation is halted');
        expect(text()).toContain('cannot resume, retry or cancel');
        const labels = Array.from(document.querySelectorAll('button, a')).map(e => e.textContent?.toLowerCase() ?? '');
        for (const banned of ['retry', 'abandon', 'emergency', 'bypass', 'force', 'cancel operation', 'resume'])
            expect(labels.filter(l => l.includes(banned) && !l.includes('try again'))).toEqual([]);
    });

    it('shows a halted Job action pod and its logs only while the log panel is open', async () => {
        const reads = vi.spyOn(demoTransport, 'readActionLogs');
        const r = await open(`/services/data/pxc/operations/${uuidFrom('data/pxc/halted')}`);
        const job = byTestId('action-job')!;
        expect(job.textContent).toContain('pxc-verify-quorum-');
        expect(job.textContent).toContain('quorum-check');
        expect(job.textContent).toContain('registry.demo.invalid/kfm/pxc-tools:8.0');
        expect(job.textContent).toContain('Error');
        expect(byTestId('grafana-link')?.getAttribute('href')).toMatch(/^https:\/\/grafana\.demo\.invalid\//);
        expect(text()).not.toMatch(/never shown/i);
        await settle(5000);
        expect(reads).not.toHaveBeenCalled();

        await click(button('Show logs'));
        await settle();
        expect(byTestId('log-text')?.textContent).toContain('ERROR: quorum was not reached within 90 s.');
        const opened = reads.mock.calls.length;
        expect(opened).toBeGreaterThan(0);

        // Leaving the page ends the reads.
        await r.push('/services/data/pxc/operations');
        await routeIs(r, 'timeline');
        await settle(10_000);
        expect(reads.mock.calls.length).toBe(opened);
    });

    it('shows read-only and disables switchover for a viewer', async () => {
        demoControls.role = 'Viewer';
        const refreshing = retrySession();
        await settle();
        await refreshing;
        await open('/services/data/postgresql');
        // The YAML is Operator-only, so a viewer is not offered it.
        expect(byTestId('yaml-open')).toBeNull();
        await openSwitchover();
        expect(openDialog().textContent).toContain('Read-only');
        expect(button('Review failover').disabled).toBe(true);
        expect(text()).toContain('Read-only: your account cannot submit switchovers.');
    });

    it('marks data stale during an outage, disables submission, then recovers', async () => {
        await open('/services/data/postgresql');
        await openSwitchover();
        expect(button('Review failover').disabled).toBe(false);

        demoControls.outage = true;
        await settle(12_000);
        expect(text()).toContain('This view may be out of date.');
        expect(button('Review failover').disabled).toBe(true);
        expect(text()).toContain('Data is stale');

        demoControls.outage = false;
        await settle(10_000);
        expect(text()).not.toContain('This view may be out of date.');
        expect(button('Review failover').disabled).toBe(false);
    });

    it('opens switchover in a dialog beside Refresh and hands off to the confirmation, one dialog at a time', async () => {
        const submit = vi.spyOn(demoTransport, 'submitOperation');
        await open('/services/data/postgresql');
        const trigger = byTestId<HTMLButtonElement>('switchover-open')!;
        // Switchover sits immediately after Refresh, then View YAML, and the switchover choices are not on the page until it is used.
        expect(button('Refresh').nextElementSibling).toBe(trigger);
        expect(trigger.nextElementSibling).toBe(byTestId('yaml-open'));
        expect(document.querySelectorAll('dialog[open]')).toHaveLength(0);
        expect(byTestId('modes-Failover')).toBeNull();

        await openSwitchover();
        expect(openDialog().textContent).toContain('Switchover and emergency failover');
        await click(button(/^\s*Close\s*$/));
        expect(document.querySelectorAll('dialog[open]')).toHaveLength(0);
        expect(document.activeElement).toBe(trigger);

        await openSwitchover();
        await click(button('Review failover'));
        expect(openDialog().textContent).toContain('Choose a switchover mode');
        expect(byTestId('modes-Failover')).toBeNull(); // the switchover dialog closed first
        await click(button(/^\s*Cancel\s*$/));
        expect(document.querySelectorAll('dialog[open]')).toHaveLength(0);
        expect(document.activeElement).toBe(trigger);
        expect(submit).not.toHaveBeenCalled();
    });

    it('reads the service YAML only on request and shows it as escaped, read-only text', async () => {
        const read = vi.spyOn(demoTransport, 'getServiceYaml');
        await open('/services/data/postgresql');
        await settle(5000);
        expect(read).not.toHaveBeenCalled();

        await click(byTestId('yaml-open')!);
        expect(openDialog().querySelector('[aria-label="Loading YAML"]')).not.toBeNull();
        await settle();
        expect(read).toHaveBeenCalledTimes(1);
        expect(read.mock.calls[0]!.slice(0, 2)).toEqual(['data', 'postgresql']);
        const yaml = byTestId('service-yaml')!;
        expect(yaml.textContent).toContain('kind: FailoverService');
        expect(yaml.textContent).toContain('name: postgresql');
        expect(openDialog().querySelector('textarea, input, [contenteditable]')).toBeNull();
        await click(button(/^\s*Close\s*$/));
        expect(document.activeElement).toBe(byTestId('yaml-open'));

        // Markup in the manifest is shown as text, never rendered.
        read.mockResolvedValueOnce({ yaml: 'note: <img src=x onerror=alert(1)><b>bold</b>' });
        await click(byTestId('yaml-open')!);
        await settle();
        expect(byTestId('service-yaml')!.textContent).toContain('<img src=x onerror=alert(1)><b>bold</b>');
        expect(byTestId('service-yaml')!.querySelector('img, b')).toBeNull();
        await click(button(/^\s*Close\s*$/));

        // A failed read says so and can be tried again.
        demoControls.outage = true;
        await click(byTestId('yaml-open')!);
        await settle();
        expect(byTestId('service-yaml')).toBeNull();
        expect(openDialog().querySelector('.notice.danger')).not.toBeNull();
        demoControls.outage = false;
        await click(button('Try again'));
        await settle();
        expect(byTestId('service-yaml')?.textContent).toContain('kind: FailoverService');
    });

    it('replaces the page with sign-in when the session ends, and never shows stale data', async () => {
        await open('/');
        demoControls.signedIn = false;
        await settle(11_000);
        expect(auth.status).toBe('signed-out');
        expect(text()).toContain('Your session ended');
        // The page content (not the demo banner's help text) no longer shows any service data.
        expect(document.querySelector('#main-content')?.textContent).not.toContain('PostgreSQL');

        await click(button('Sign in'));
        await settle(600);
        expect(auth.status).toBe('signed-in');
    });
});
