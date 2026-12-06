// @vitest-environment happy-dom
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils';
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { createMemoryHistory, createRouter } from 'vue-router';

import App from './App.vue';
import { setTransportForTests } from './api';
import { auth } from './composables/auth';
import { retrySession, startSession } from './composables/session';
import { resetSwitchoversForTests } from './composables/switchover';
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

        await click(button('Review failover'));
        const dialog = document.querySelector('dialog')!;
        expect(dialog.textContent).toContain('Confirm planned switchover');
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
        await click(button('Review failover'));
        await click(button('Switch JetStream to Failover site'));
        await settle(400);
        await routeIs(r, 'operation');
        for (let i = 0; i < 30 && !/Halted at post-actions/i.test(text()); i++) await settle(2000);
        expect(text()).toMatch(/Halted at post-actions and verification/i);
        expect(text()).toContain('2 of 5 durable consumers have not resumed.');
        expect(text()).not.toContain('is the verified serving site');
    });

    it('has no retry, abandon, emergency or bypass controls', async () => {
        await open('/services/data/pxc');
        expect(text()).toContain('This operation is halted');
        expect(text()).toContain('cannot resume, retry or cancel');
        const labels = Array.from(document.querySelectorAll('button, a')).map(e => e.textContent?.toLowerCase() ?? '');
        for (const banned of ['retry', 'abandon', 'emergency', 'bypass', 'force', 'cancel operation', 'resume'])
            expect(labels.filter(l => l.includes(banned) && !l.includes('try again'))).toEqual([]);
    });

    it('shows read-only and disables switchover for a viewer', async () => {
        demoControls.role = 'Viewer';
        const refreshing = retrySession();
        await settle();
        await refreshing;
        await open('/services/data/postgresql');
        expect(text()).toContain('Read-only');
        expect(button('Review failover').disabled).toBe(true);
        expect(text()).toContain('Read-only: your account cannot submit switchovers.');
    });

    it('marks data stale during an outage, disables submission, then recovers', async () => {
        await open('/services/data/postgresql');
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
