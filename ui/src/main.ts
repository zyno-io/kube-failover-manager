import '@fontsource-variable/inter';
import '@zyno-io/vue-foundation/dist/vue-foundation.css';
import { configureVf, installVf } from '@zyno-io/vue-foundation';
import { createApp } from 'vue';

import './styles/thinpost.scss';
import './styles/app.scss';
import './theme';

import { initTransport } from '@/api';
import { startSession } from '@/composables/session';

import App from './App.vue';
import { router } from './router';

async function boot() {
    // Choose the transport first: the generated client against the relative API, or (demo builds only) the local demo.
    await initTransport();

    const app = createApp(App);
    installVf(app);
    configureVf({ errorHandler: err => console.error(err) });
    app.use(router);

    startSession();
    await router.isReady();
    app.mount('#app');
}

void boot();
