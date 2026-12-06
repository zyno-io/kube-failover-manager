// Mirrors src/theme.ts: apply the stored light/dark choice (or the system preference) before first paint.
(function () {
    try {
        var stored = localStorage.getItem('kfm:theme');
        var dark = stored === 'dark' || (stored !== 'light' && window.matchMedia('(prefers-color-scheme: dark)').matches);
        document.documentElement.classList.toggle('dark', dark);
    } catch (e) {
        /* storage unavailable: theme.ts applies the system preference */
    }
})();
