/// <reference types="vite/client" />

/**
 * True only in builds made with `vite --mode demo`. Replaced at build time, so the demo transport
 * and its data are removed from every normal build.
 */
declare const __KFM_DEMO__: boolean;
