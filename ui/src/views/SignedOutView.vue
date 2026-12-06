<template>
    <section class="card signed-out" aria-labelledby="signin-h">
        <div class="card-body">
            <AppIcon name="lock" class="big" />
            <h1 id="signin-h">{{ heading }}</h1>
            <p class="muted">{{ body }}</p>
            <p v-if="expired" class="muted">Nothing on this page can be refreshed or submitted until you sign in again. You come back to this page afterwards.</p>
            <p v-if="!demo" class="muted fine">Sign-in goes through your organisation's identity provider.</p>
            <p v-else class="muted fine">This is a local demo. Signing in just restores the demo session.</p>
            <button type="button" class="btn primary lg" :disabled="busy" @click="go">
                <AppIcon name="user" />{{ busy ? 'Signing in…' : 'Sign in' }}
            </button>
        </div>
    </section>
</template>

<script lang="ts" setup>
import { computed, ref } from 'vue';
import { useRoute } from 'vue-router';

import { isDemo } from '@/api';
import { auth } from '@/composables/auth';
import { signIn } from '@/composables/session';

import AppIcon from '@/components/AppIcon.vue';

const route = useRoute();
const busy = ref(false);
const demo = isDemo;

const expired = computed(() => auth.reason === 'expired');
const heading = computed(() => (auth.reason === 'expired' ? 'Your session ended' : auth.reason === 'signed-out' ? 'You signed out' : 'Sign in to the console'));
const body = computed(() =>
    auth.reason === 'expired'
        ? 'Sessions are short-lived, and yours is no longer valid.'
        : auth.reason === 'signed-out'
          ? 'Your session was removed from this browser.'
          : 'Sign in to see service state and run planned switchovers.'
);

async function go() {
    busy.value = true;
    try {
        // Navigates to the identity provider; the server validates the return path as a same-origin console route.
        await signIn(route.fullPath);
    } finally {
        busy.value = false;
    }
}
</script>

<style lang="scss" scoped>
.signed-out {
    width: min(460px, 100%);
    margin: 48px auto;

    .card-body {
        display: flex;
        flex-direction: column;
        align-items: flex-start;
        gap: 10px;
        padding: 24px;
    }

    h1 {
        font-size: 18px;
        font-weight: 650;
    }

    .big {
        font-size: 22px;
        color: var(--text-3);
    }

    .fine {
        font-size: 12.5px;
    }
}
</style>
