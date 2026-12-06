const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' });
const timeOnly = new Intl.DateTimeFormat(undefined, { timeStyle: 'medium' });

export function parseTime(iso: string | undefined | null): number | null {
    if (!iso) return null;
    const ms = Date.parse(iso);
    return Number.isNaN(ms) ? null : ms;
}

export function formatDateTime(iso: string | undefined | null): string {
    const ms = parseTime(iso);
    return ms === null ? '—' : dateTime.format(ms);
}

export function formatTime(iso: string | undefined | null): string {
    const ms = parseTime(iso);
    return ms === null ? '—' : timeOnly.format(ms);
}

/** "12s ago", "4m ago". The browser clock can differ from the coordinator's, so small negatives read as "just now". */
export function formatAge(iso: string | number | undefined | null, now: number): string {
    const ms = typeof iso === 'number' ? iso : parseTime(iso);
    if (ms === null) return 'unknown';
    const secs = Math.round((now - ms) / 1000);
    if (secs < 5) return 'just now';
    if (secs < 60) return `${secs}s ago`;
    const mins = Math.floor(secs / 60);
    if (mins < 60) return `${mins}m ago`;
    const hours = Math.floor(mins / 60);
    if (hours < 48) return `${hours}h ${mins % 60}m ago`;
    return `${Math.floor(hours / 24)}d ago`;
}

export function formatDuration(ms: number): string {
    if (!Number.isFinite(ms) || ms < 0) return '—';
    const secs = Math.round(ms / 1000);
    if (secs < 60) return `${secs}s`;
    const mins = Math.floor(secs / 60);
    if (mins < 60) return `${mins}m ${secs % 60}s`;
    return `${Math.floor(mins / 60)}h ${mins % 60}m`;
}

export function formatDelay(ms: number): string {
    return `${Math.max(1, Math.round(ms / 1000))}s`;
}

export function shortId(id: string): string {
    return id.slice(0, 8);
}

/** Only a same-origin console path may be used as a sign-in return target. */
export function safeReturnPath(path: string): string {
    return path.startsWith('/') && !path.startsWith('//') && !path.includes('\\') ? path.slice(0, 2048) : '/';
}
