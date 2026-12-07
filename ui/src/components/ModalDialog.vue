<template>
    <dialog ref="dialog" class="dialog" :class="{ wide }" :aria-labelledby="titleId" :aria-describedby="describedBy" @cancel.prevent="onCancel">
        <div v-if="open" class="dialog-card">
            <header class="dialog-header">
                <h2 :id="titleId">{{ title }}</h2>
            </header>
            <div class="dialog-body">
                <slot />
            </div>
            <footer class="dialog-footer">
                <slot name="footer" />
            </footer>
        </div>
    </dialog>
</template>

<script lang="ts" setup>
// A native <dialog> opened with showModal(): the browser provides the modal semantics, makes the rest
// of the page inert, contains Tab focus and restores focus to the opener. Escape is routed through
// `close` so a request in flight (`locked`) can never be dismissed from under the operator. `closed` fires once
// the native dialog has actually left the top layer, so a caller can open the next dialog without stacking them.
import { nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';

const props = defineProps<{
    open: boolean;
    title: string;
    locked?: boolean;
    describedBy?: string;
    /** A wider card for read-only content such as manifests. */
    wide?: boolean;
}>();

const emit = defineEmits<{ close: []; closed: [] }>();

const dialog = ref<HTMLDialogElement>();
const titleId = `dlg-${useId()}`;

function sync() {
    const el = dialog.value;
    if (!el) return;
    if (props.open && !el.open) {
        el.showModal();
        // Land on the explicit safe choice when the content marks one, otherwise the first control.
        void nextTick(() => el.querySelector<HTMLElement>('[data-autofocus]')?.focus());
    } else if (!props.open && el.open) {
        el.close();
        emit('closed');
    }
}

function onCancel() {
    if (!props.locked) emit('close');
}

watch(() => props.open, () => void nextTick(sync));
onMounted(sync);
onBeforeUnmount(() => dialog.value?.open && dialog.value.close());
</script>

<style lang="scss">
dialog.dialog {
    width: min(560px, calc(100vw - 24px));
    max-height: calc(100dvh - 24px);
    padding: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius-lg);
    background: var(--surface);
    color: var(--text);
    box-shadow: var(--shadow-lg);
    overflow: hidden;

    &.wide {
        width: min(880px, calc(100vw - 24px));
    }

    &::backdrop {
        background: rgba(10, 12, 16, 0.42);
        backdrop-filter: blur(2px);
    }
}

.dialog-card {
    display: flex;
    flex-direction: column;
    max-height: calc(100dvh - 24px);
}

.dialog-header {
    padding: 14px 18px;
    border-bottom: 1px solid var(--border);

    h2 {
        font-size: 15px;
        font-weight: 600;
    }
}

.dialog-body {
    display: flex;
    flex-direction: column;
    gap: 12px;
    padding: 16px 18px;
    overflow: auto;
    color: var(--text-2);
}

.dialog-footer {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 8px;
    padding: 12px 18px;
    border-top: 1px solid var(--border);
    background: var(--surface-2);
}

@media (max-width: 520px) {
    .dialog-footer {
        flex-direction: column-reverse;

        .btn {
            width: 100%;
            height: 40px;
        }
    }
}
</style>
