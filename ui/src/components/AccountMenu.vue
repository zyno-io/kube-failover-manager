<template>
    <DropdownMenu v-if="auth.session" label="Account" kind="popover" trigger-class="account-trigger">
        <template #trigger>
            <AppIcon name="user" />
            <span class="account-name">{{ auth.session.user.displayName }}</span>
        </template>
        <div class="account">
            <dl class="account-facts">
                <div>
                    <dt>Signed in as</dt>
                    <dd>
                        {{ auth.session.user.displayName }}
                        <span v-if="!isOperator" class="tag"><AppIcon name="eye" />Read-only</span>
                        <span v-else class="tag">Operator</span>
                    </dd>
                </div>
                <div>
                    <dt>Environment</dt>
                    <dd>{{ auth.session.environment }}</dd>
                </div>
                <div>
                    <dt>Coordinator</dt>
                    <dd class="mono">{{ auth.session.coordinatorClusterId }}</dd>
                </div>
            </dl>
            <p v-if="signOutError" class="notice danger" role="alert">
                <AppIcon name="alert-circle" />
                <span class="notice-body">Sign-out failed. {{ signOutError }} You are still signed in.</span>
            </p>
            <button type="button" class="btn sm" :disabled="signingOut" @click="doSignOut"><AppIcon name="log-out" />{{ signingOut ? 'Signing out…' : 'Sign out' }}</button>
        </div>
    </DropdownMenu>
</template>

<script lang="ts" setup>
import { ref } from 'vue';

import { describeError } from '@/lib/messages';
import { auth } from '@/composables/auth';
import { signOut, useSessionInfo } from '@/composables/session';

import AppIcon from './AppIcon.vue';
import DropdownMenu from './DropdownMenu.vue';

const { isOperator } = useSessionInfo();
const signingOut = ref(false);
const signOutError = ref('');

async function doSignOut() {
    if (signingOut.value) return;
    signingOut.value = true;
    signOutError.value = '';
    // A single POST, not retried. On failure the session is untouched and the operator sees why.
    const err = await signOut();
    signingOut.value = false;
    if (err) signOutError.value = describeError(err).title;
}
</script>

<style lang="scss" scoped>
.account {
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-width: 230px;
    padding: 8px;
}

.account-facts {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin: 0;

    dt {
        color: var(--text-3);
        font-size: 11.5px;
    }

    dd {
        margin: 2px 0 0;
        font-size: 13px;
        overflow-wrap: anywhere;
    }
}

.account-name {
    max-width: 140px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
}

@media (max-width: 640px) {
    .account-name {
        display: none;
    }
}
</style>
