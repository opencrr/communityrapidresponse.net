/**
 * Recognises the server's refusals to check a password: too many wrong guesses (429) or the
 * check being unavailable (503). Kept free of app imports so any page or module can use it.
 */

const REFUSALS = {
    password_attempts_exceeded: 429,
    password_check_unavailable: 503,
};

/**
 * @param {unknown} err - an ApiError (or anything shaped like one)
 * @returns {string|null} the server's message for a password-check refusal, otherwise null
 */
export function passwordCheckServerMessage(err) {
    const code = err && err.data && err.data.error;
    if (!code || REFUSALS[code] !== err.status) {
        return null;
    }
    const message = err.data.message;
    return typeof message === 'string' && message ? message : null;
}
