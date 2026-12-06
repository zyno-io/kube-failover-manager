import vue from '@vitejs/plugin-vue';
import { fileURLToPath, URL } from 'node:url';
import { defineConfig } from 'vitest/config';

export default defineConfig({
    plugins: [vue()],
    resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
    // The suite exercises the demo transport, so the demo flag is on here only.
    define: { __KFM_DEMO__: JSON.stringify(true) },
    test: {
        environment: 'node',
        include: ['src/**/*.test.ts'],
        // Vue Foundation takes named imports from CommonJS lodash; let Vite process it as it does in the real build.
        server: { deps: { inline: ['@zyno-io/vue-foundation'] } }
    }
});
