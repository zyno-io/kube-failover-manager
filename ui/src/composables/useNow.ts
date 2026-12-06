import { getCurrentScope, onScopeDispose, readonly, ref } from 'vue';

// One shared one-second clock for relative times and staleness. It only ticks while the tab is visible.
const now = ref(Date.now());
let subscribers = 0;
let timer: ReturnType<typeof setInterval> | undefined;

const visible = () => typeof document === 'undefined' || document.visibilityState === 'visible';
const tick = () => {
    now.value = Date.now();
};
const onVisibility = () => {
    if (visible()) tick();
};

function start() {
    if (timer !== undefined) return;
    timer = setInterval(() => {
        if (visible()) tick();
    }, 1000);
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onVisibility);
}

function stop() {
    clearInterval(timer);
    timer = undefined;
    if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVisibility);
}

export function useNow() {
    if (getCurrentScope()) {
        subscribers++;
        start();
        onScopeDispose(() => {
            subscribers--;
            if (subscribers === 0) stop();
        });
    }
    return readonly(now);
}

/** Test hook: pin the shared clock. */
export function setNowForTests(ms: number) {
    now.value = ms;
}
