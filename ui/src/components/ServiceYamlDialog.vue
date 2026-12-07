<template>
    <ModalDialog :open="open" :title="`${namespace}/${name} YAML`" :described-by="descId" wide @close="$emit('close')" @closed="$emit('closed')">
        <p :id="descId" class="intro">The current FailoverService configuration, without runtime state. Read-only: change it through your usual deployment tooling.</p>

        <LoadingBlock v-if="status === 'loading'" label="Loading YAML" />
        <ErrorNotice v-else-if="status === 'error' && error" :description="describeError(error)" retry-label="Try again" @retry="load" />
        <pre v-else-if="status === 'loaded'" class="yaml" tabindex="0" :aria-label="`YAML for ${namespace}/${name}`" data-testid="service-yaml"><code>{{ yaml }}</code></pre>

        <template #footer>
            <button type="button" class="btn" :disabled="status === 'loading'" :aria-busy="status === 'loading'" @click="load">
                <AppIcon name="refresh" :class="{ spin: status === 'loading' }" />Reload
            </button>
            <button type="button" class="btn" data-autofocus @click="$emit('close')">Close</button>
        </template>
    </ModalDialog>
</template>

<script lang="ts" setup>
import { onBeforeUnmount, ref, useId, watch } from 'vue';

import { ApiError, transport } from '@/api';
import { describeError } from '@/lib/messages';

import AppIcon from './AppIcon.vue';
import ErrorNotice from './ErrorNotice.vue';
import LoadingBlock from './LoadingBlock.vue';
import ModalDialog from './ModalDialog.vue';

const props = defineProps<{ open: boolean; namespace: string; name: string }>();
defineEmits<{ close: []; closed: [] }>();

const descId = `yaml-desc-${useId()}`;
const status = ref<'idle' | 'loading' | 'loaded' | 'error'>('idle');
const yaml = ref('');
const error = ref<ApiError | null>(null);
let controller: AbortController | null = null;

function cancel() {
    controller?.abort();
    controller = null;
}

/** Read on demand only: once per opening and on an explicit reload. The text is shown as-is and never parsed. */
async function load() {
    cancel();
    const c = new AbortController();
    controller = c;
    status.value = 'loading';
    error.value = null;
    try {
        const res = await transport().getServiceYaml(props.namespace, props.name, { signal: c.signal });
        if (controller !== c) return;
        yaml.value = res.yaml;
        status.value = 'loaded';
    } catch (e) {
        if (controller !== c) return;
        const err = e instanceof ApiError ? e : new ApiError('malformed', e instanceof Error ? e.message : 'Unexpected failure.');
        if (err.kind === 'aborted') return;
        error.value = err;
        status.value = 'error';
    } finally {
        if (controller === c) controller = null;
    }
}

watch(
    () => props.open,
    open => {
        if (open) void load();
        else {
            cancel();
            status.value = 'idle';
            yaml.value = '';
            error.value = null;
        }
    },
    { immediate: true }
);
onBeforeUnmount(cancel);
</script>

<style lang="scss" scoped>
.intro {
    font-size: 13px;
}

.yaml {
    max-height: min(60vh, 560px);
    margin: 0;
    padding: 10px 12px;
    overflow: auto;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--surface-2);
    color: var(--text);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 1.5;
    white-space: pre;
    tab-size: 2;

    code {
        font: inherit;
        background: none;
        padding: 0;
        border: 0;
    }
}
</style>
