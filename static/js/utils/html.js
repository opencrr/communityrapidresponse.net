const ESCAPE_MAP = {
    '&': '&amp;',
    '<': '&lt;',
    '>': '&gt;',
    '"': '&quot;',
    "'": '&#39;'
};

export function escapeHtml(text) {
    if (!text) return '';
    return String(text).replace(/[&<>"']/g, char => ESCAPE_MAP[char]);
}

export function safeUrl(rawUrl) {
    if (!rawUrl) return '#';
    try {
        const parsed = new URL(rawUrl, window.location.origin);
        if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
            return parsed.href;
        }
    } catch (e) { /* malformed URL */ }
    return '#';
}
