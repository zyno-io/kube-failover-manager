<template>
    <aside class="demo" aria-label="Local demo">
        <div class="demo-inner">
            <div class="demo-line">
                <p class="demo-title">
                    <AppIcon name="alert-triangle" />
                    <strong>Local demo.</strong> Sample data from a built-in simulation. No request reaches any coordinator or infrastructure.
                </p>
                <div class="demo-controls">
                    <label class="ctl">
                        <span>View as</span>
                        <select v-model="controls.role" class="select" @change="refreshSession">
                            <option value="Operator">Operator</option>
                            <option value="Viewer">Viewer (read-only)</option>
                        </select>
                    </label>
                    <label class="ctl check">
                        <input v-model="controls.outage" type="checkbox" />
                        <span>Simulate coordinator outage</span>
                    </label>
                    <button type="button" class="btn sm" @click="reset"><AppIcon name="refresh" />Reset demo</button>
                </div>
            </div>
            <details class="scenarios">
                <summary>What to try</summary>
                <ul>
                    <li><strong>PostgreSQL</strong>: planned failover to the Failover site, then watch it reach verified success.</li>
                    <li>
                        <strong>PostgreSQL, emergency</strong>: choose Emergency failover. It fences the source, records a recovery point and waits. The first
                        approval is refused because the point was re-recorded; review the new point, approve it, and watch it finish.
                    </li>
                    <li><strong>Redis</strong>: serving from Failover; run a failback to Primary. Its emergency failback is configured but invalid, so only Planned is offered.</li>
                    <li><strong>SIPbridge</strong>: the first confirmation is rejected as stale (another change landed). Review and confirm again.</li>
                    <li><strong>RTPbridge</strong>: the first request is recorded but its response is lost. The outcome is looked up by request ID, never re-sent.</li>
                    <li><strong>JetStream</strong>: a switchover that halts at consumer verification.</li>
                    <li><strong>PXC</strong>: already halted at quorum verification, with its Failover site not ready.</li>
                </ul>
            </details>
        </div>
    </aside>
</template>

<script lang="ts" setup>
import { retrySession } from '@/composables/session';
import AppIcon from '@/components/AppIcon.vue';

import { demoControls as controls, resetDemo } from './transport';

function refreshSession() {
    void retrySession();
}

function reset() {
    resetDemo();
    // The simulation restarts from its initial state; reload so every view and pending request starts clean too.
    try {
        for (const k of Object.keys(sessionStorage)) if (k.startsWith('kfm:request:demo:')) sessionStorage.removeItem(k);
    } catch {
        // storage unavailable
    }
    window.location.assign('/');
}
</script>

<style lang="scss" scoped>
.demo {
    border-bottom: 1px solid var(--warning-border);
    background: var(--warning-soft);
    color: var(--text-2);
    font-size: 12.5px;
}

.demo-inner {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px 16px;
}

.demo-line {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 8px 16px;
}

.demo-title {
    display: flex;
    align-items: center;
    gap: 8px;

    strong {
        color: var(--text);
    }

    .icon {
        color: var(--warning);
    }
}

.demo-controls {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px 14px;
}

.ctl {
    display: flex;
    align-items: center;
    gap: 6px;

    .select {
        height: 26px;
        font-size: 12px;
    }
}

.scenarios {
    summary {
        width: fit-content;
        cursor: pointer;
        color: var(--text);
        font-weight: 500;
    }

    ul {
        margin: 6px 0 2px;
        padding-left: 18px;
    }
}

@media (max-width: 640px) {
    .demo-inner {
        padding: 8px 12px;
    }
}
</style>
