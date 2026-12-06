import { ref } from 'vue';

/** Text for the page-wide polite live region. Used for meaningful changes only (never every poll). */
export const announcement = ref('');
let flip = false;

export function announce(message: string) {
    // Alternate an invisible suffix so repeating the same sentence is still announced.
    flip = !flip;
    announcement.value = flip ? message : `${message}​`;
}
