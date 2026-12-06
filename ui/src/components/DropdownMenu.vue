<template>
    <div ref="root" class="dd" @keydown="onKeydown" @focusout="onFocusout">
        <button
            ref="trigger"
            type="button"
            class="btn ghost dd-trigger"
            :class="triggerClass"
            :aria-label="label"
            :aria-haspopup="kind === 'menu' ? 'menu' : 'true'"
            :aria-expanded="open"
            :aria-controls="open ? panelId : undefined"
            @click="toggle"
        >
            <slot name="trigger" />
        </button>
        <div v-if="open" :id="panelId" class="dd-panel" :class="align" :role="kind === 'menu' ? 'menu' : 'group'" :aria-label="label" @click="onPanelClick">
            <slot :close="close" />
        </div>
    </div>
</template>

<script lang="ts" setup>
import { nextTick, onBeforeUnmount, ref, useId } from 'vue';

const props = withDefaults(
    defineProps<{
        label: string;
        /** `menu`: a list of actions with arrow-key navigation. `popover`: arbitrary content opened by a button. */
        kind?: 'menu' | 'popover';
        align?: 'left' | 'right';
        triggerClass?: string;
    }>(),
    { kind: 'menu', align: 'right', triggerClass: undefined }
);

const root = ref<HTMLElement>();
const trigger = ref<HTMLButtonElement>();
const open = ref(false);
const panelId = `dd-${useId()}`;

const items = () => Array.from(root.value?.querySelectorAll<HTMLElement>('[role^="menuitem"]') ?? []);

async function openMenu() {
    open.value = true;
    document.addEventListener('pointerdown', onOutside, true);
    if (props.kind === 'menu') {
        await nextTick();
        const list = items();
        (list.find(i => i.getAttribute('aria-checked') === 'true') ?? list[0])?.focus();
    }
}

function close(returnFocus = false) {
    open.value = false;
    document.removeEventListener('pointerdown', onOutside, true);
    if (returnFocus) trigger.value?.focus();
}

function toggle() {
    if (open.value) close();
    else void openMenu();
}

function onOutside(e: Event) {
    if (root.value && !root.value.contains(e.target as Node)) close();
}

function onFocusout(e: FocusEvent) {
    const next = e.relatedTarget as Node | null;
    if (open.value && next && root.value && !root.value.contains(next)) close();
}

function onPanelClick(e: MouseEvent) {
    // Choosing an item closes a menu; a popover stays open for its own controls.
    if (props.kind === 'menu' && (e.target as HTMLElement).closest('[role^="menuitem"]')) close(true);
}

function onKeydown(e: KeyboardEvent) {
    if (!open.value) return;
    if (e.key === 'Escape') {
        e.stopPropagation();
        close(true);
        return;
    }
    if (props.kind !== 'menu') return;
    const list = items();
    const at = list.indexOf(document.activeElement as HTMLElement);
    const move = (i: number) => {
        e.preventDefault();
        list[(i + list.length) % list.length]?.focus();
    };
    if (e.key === 'ArrowDown') move(at + 1);
    else if (e.key === 'ArrowUp') move(at - 1);
    else if (e.key === 'Home') move(0);
    else if (e.key === 'End') move(list.length - 1);
    else if (e.key === 'Tab') close();
}

onBeforeUnmount(() => document.removeEventListener('pointerdown', onOutside, true));
</script>

<style lang="scss">
.dd {
    position: relative;
}

.dd-trigger {
    gap: 6px;
}

.dd-panel {
    position: absolute;
    top: calc(100% + 6px);
    z-index: 60;
    min-width: 200px;
    max-width: calc(100vw - 16px);
    padding: 4px;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    box-shadow: var(--shadow-md);

    &.right {
        right: 0;
    }

    &.left {
        left: 0;
    }
}

.menu-item {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 7px 10px;
    border: 0;
    border-radius: var(--radius-sm);
    background: none;
    color: var(--text);
    font: inherit;
    font-size: 13px;
    text-align: left;
    cursor: pointer;

    &:hover,
    &:focus-visible {
        background: var(--surface-2);
        text-decoration: none;
    }

    .check {
        margin-left: auto;
        color: var(--accent);
    }
}
</style>
