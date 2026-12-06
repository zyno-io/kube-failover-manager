<template>
    <AppShell>
        <template v-if="DemoBanner" #banner><component :is="DemoBanner" /></template>

        <LoadingBlock v-if="auth.status === 'loading'" label="Checking your session" />

        <section v-else-if="auth.status === 'unavailable'" class="card" aria-labelledby="unavail-h">
            <div class="card-body unavailable">
                <h1 id="unavail-h">The console could not check your session</h1>
                <p class="muted">{{ auth.error ? describeError(auth.error).title : 'The console is not reachable.' }} It will try again automatically.</p>
                <p>
                    <button type="button" class="btn" @click="retrySession()"><AppIcon name="refresh" />Try now</button>
                </p>
            </div>
        </section>

        <SignedOutView v-else-if="auth.status === 'signed-out'" />

        <RouterView v-else v-slot="{ Component, route }">
            <!-- Keyed by URL so each service or operation gets its own pollers and they stop on navigation. -->
            <component :is="Component" :key="route.fullPath" />
        </RouterView>
    </AppShell>

    <OverlayContainer />
    <div class="sr-only" role="status" aria-live="polite" aria-atomic="true">{{ announcement }}</div>
</template>

<script lang="ts" setup>
import { OverlayContainer } from '@zyno-io/vue-foundation';
import { defineAsyncComponent } from 'vue';

import { announcement } from '@/composables/announce';
import { auth } from '@/composables/auth';
import { retrySession } from '@/composables/session';
import { describeError } from '@/lib/messages';
import SignedOutView from '@/views/SignedOutView.vue';

import AppIcon from '@/components/AppIcon.vue';
import AppShell from '@/components/AppShell.vue';
import LoadingBlock from '@/components/LoadingBlock.vue';

// Only a build made with `--mode demo` contains the demo banner (and the demo transport behind it);
// the constant is replaced at build time, so a normal build drops this import entirely.
const DemoBanner = __KFM_DEMO__ ? defineAsyncComponent(() => import('@/demo/DemoBanner.vue')) : null;
</script>

<style lang="scss" scoped>
.unavailable {
    display: flex;
    flex-direction: column;
    gap: 8px;

    h1 {
        font-size: 18px;
        font-weight: 650;
    }
}
</style>
