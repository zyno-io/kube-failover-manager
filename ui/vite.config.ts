import vue from '@vitejs/plugin-vue';
import { fileURLToPath, URL } from 'node:url';
import { defineConfig } from 'vite';

// Same-origin model (as PixelCI): production serves this SPA and /api/v1 from one HTTPS origin,
// so the app only ever uses relative URLs. During development Vite proxies /api to a local console
// process. The target is a development-time setting only; the UI has no endpoint or credential input.
const DEV_API_TARGET = process.env.KFM_CONSOLE_API_URL ?? 'http://127.0.0.1:8080';

export default defineConfig(({ mode }) => {
    // The local demo transport exists only in builds made with `--mode demo`.
    const demo = mode === 'demo';
    return {
        plugins: [vue()],
        resolve: {
            alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) }
        },
        define: {
            __KFM_DEMO__: JSON.stringify(demo)
        },
        server: {
            port: 5173,
            // Demo mode never talks to a backend, so it gets no proxy at all.
            proxy: demo ? undefined : { '/api': { target: DEV_API_TARGET, changeOrigin: false } }
        },
        build: {
            target: 'es2022',
            sourcemap: false
        }
    };
});
