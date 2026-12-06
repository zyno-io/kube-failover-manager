import { watchEffect } from 'vue';

/** Keep the document title in step with the data on screen (a service label, an operation ID). */
export function usePageTitle(title: () => string | null | undefined) {
    watchEffect(() => {
        const t = title();
        if (t) document.title = `${t} · Kube Failover Manager`;
    });
}
