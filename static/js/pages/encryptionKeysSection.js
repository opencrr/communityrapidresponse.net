/**
 * The "Encryption keys" section of the profile page: unlock this device's key with the account
 * password, and create new keys only after the backup is known to be unopenable.
 *
 * The state machine (createEncryptionKeysSection) has no DOM and takes its dependencies as
 * arguments so it can be tested. mountEncryptionKeysSection connects it to the page.
 */

import {
    probeBackup,
    keepMatchingLocalKey,
    regenerateEncryptionKeysAfterReset,
    hasLocalKey,
    getKeyCounter,
    regenerateKeysUnderLock,
} from '../crypto/index.js';
import {
    withKeyLock,
    keyLocksAvailable,
    storeInIndexedDBHoldingLock,
    addUserIdToStoredKeyHoldingLock,
} from '../crypto/keyManager.js';
import { getUser } from '../utils/store.js';
import { escapeHtml } from '../utils/html.js';

export const INTRO_TEXT =
    'This device has no encryption key for your account, so your encrypted chat links cannot be opened. ' +
    'Enter your password to unlock your key.';

export const MESSAGES = {
    ready: 'Your encryption keys are ready on this device.',
    notSaved: 'Your key could not be saved on this device. Please try again.',
    keptLocal:
        'Your encryption key is ready on this device, but your backup could not be opened with this password. ' +
        'Logging out may remove the only working copy of your encryption key.',
    noBackup: 'You have no encryption keys yet. Log out and log in again to create them.',
    checkFailed: 'We could not check your encryption backup. Please try again.',
    locked:
        'Your backup could not be opened with this password. Check that you typed it correctly. ' +
        'If you reset your password, your old key may still be saved in another browser or device where you ' +
        'used this account and did not log out. Even if it now asks you to log in, log in there with your new ' +
        'password first, then try again here. If your key still cannot be unlocked here, you can create new keys. ' +
        'Creating new keys lets other members share the links with you again the next time they sign in. ' +
        'If no other member can open a chat link, it will be lost and must be created again.',
    created: 'New encryption keys created. Other members will share the links with you again when they sign in.',
    createdNotSaved: 'New keys were created but could not be saved on this device. Enter your password to unlock them.',
    invalidPassword: 'That password is not correct.',
    backupChanged: 'Your encryption backup has changed. Enter your password to try unlocking it again.',
    unconfirmed: 'We could not confirm whether new keys were created. Enter your password to check.',
};

/**
 * @param {object} [deps] - injectable getUserId/hasLocalKey/probeBackup/keepMatchingLocalKey/
 *   regenerateEncryptionKeysAfterReset/getKeyCounter/withKeyLock/keyLocksAvailable/
 *   storeInIndexedDBHoldingLock/addUserIdToStoredKeyHoldingLock
 */
export function createEncryptionKeysSection(deps = {}) {
    const d = {
        getUserId: () => getUser()?.id,
        hasLocalKey,
        probeBackup,
        keepMatchingLocalKey,
        regenerateEncryptionKeysAfterReset,
        getKeyCounter,
        withKeyLock,
        keyLocksAvailable,
        storeInIndexedDBHoldingLock,
        addUserIdToStoredKeyHoldingLock,
        ...deps,
    };
    // The locked check-then-rotate step is shared with the Recover flow; the other deps feed it.
    const lockedRegenerate = deps.regenerateKeysUnderLock || ((password, options) =>
        regenerateKeysUnderLock(password, options, d));

    // visible: the form is shown. message: the status text. showCreate: the create button is shown.
    const state = { visible: false, message: null, showCreate: false, busy: false };
    // What the last probe saw; present only while the create button is shown.
    let probe = null;
    // Bumped on every password edit, so a probe still running when the password changes is discarded.
    let passwordGeneration = 0;
    const listeners = [];

    const notify = () => listeners.forEach((fn) => fn(state));
    const discardProbe = () => {
        probe = null;
        state.showCreate = false;
    };
    const finish = (message, { visible = true } = {}) => {
        discardProbe();
        state.message = message;
        state.visible = visible;
    };

    const guarded = async (fn) => {
        if (state.busy) {
            return;
        }
        state.busy = true;
        notify();
        try {
            await fn();
        } finally {
            state.busy = false;
            notify();
        }
    };

    return {
        state,
        onChange: (fn) => listeners.push(fn),

        /** Show the section only when this device has no key for the signed-in account. */
        async init() {
            const userId = d.getUserId();
            let present = true;
            try {
                present = !!userId && await d.hasLocalKey(userId);
            } catch {
                present = true;
            }
            state.visible = !!userId && !present;
            notify();
            return state.visible;
        },

        /** Editing the password discards the probe result and hides the create button. */
        passwordEdited() {
            passwordGeneration += 1;
            if (state.showCreate) {
                state.message = null;
            }
            discardProbe();
            notify();
        },

        async submitUnlock(password) {
            await guarded(async () => {
                discardProbe();
                const userId = d.getUserId();
                const generation = passwordGeneration;
                let result;
                try {
                    result = await d.probeBackup(password, userId);
                } catch {
                    result = { status: 'failure' };
                }
                if (generation !== passwordGeneration && result && result.status === 'backup-locked') {
                    // The password was edited while the probe ran: this result no longer permits new keys.
                    state.message = null;
                    return;
                }
                switch (result && result.status) {
                    case 'restored':
                        if (result.localStored) {
                            finish(MESSAGES.ready, { visible: false });
                        } else {
                            finish(MESSAGES.notSaved);
                        }
                        break;
                    case 'local-key-kept':
                        finish(MESSAGES.keptLocal, { visible: false });
                        break;
                    case 'no-backup':
                        finish(MESSAGES.noBackup);
                        break;
                    case 'backup-locked':
                        probe = {
                            userId,
                            public_key: result.public_key,
                            wrapped_private_key: result.wrapped_private_key,
                        };
                        state.message = MESSAGES.locked;
                        state.showCreate = true;
                        break;
                    default:
                        finish(MESSAGES.checkFailed);
                }
            });
        },

        async confirmCreate(password) {
            if (!probe) {
                return;
            }
            await guarded(async () => {
                const taken = probe;
                // Every outcome but success needs a new probe before keys can be created again.
                discardProbe();
                const outcome = await lockedRegenerate(password, {
                    userId: taken.userId,
                    previousBackup: {
                        public_key: taken.public_key,
                        wrapped_private_key: taken.wrapped_private_key,
                    },
                });
                if (outcome.kept) {
                    finish(MESSAGES.keptLocal, { visible: false });
                } else if (outcome.failed || outcome.unavailable) {
                    // Nothing was sent: handle as the probe's failure.
                    finish(MESSAGES.checkFailed);
                } else if (outcome.status === 'rekey-pending' && outcome.localStored) {
                    finish(MESSAGES.created, { visible: false });
                } else if (outcome.status === 'rekey-pending') {
                    finish(MESSAGES.createdNotSaved);
                } else if (outcome.status === 'invalid-password') {
                    finish(MESSAGES.invalidPassword);
                } else if (outcome.status === 'backup-changed') {
                    finish(MESSAGES.backupChanged);
                } else if (outcome.serverMessage) {
                    finish(`${outcome.serverMessage} Your encryption keys were not changed.`);
                } else {
                    finish(MESSAGES.unconfirmed);
                }
            });
        },
    };
}

/**
 * Render the section HTML and wire it to a controller.
 * @param {HTMLElement} root - the section element
 * @param {object} [deps] - passed to createEncryptionKeysSection
 */
export async function mountEncryptionKeysSection(root, deps = {}) {
    const controller = createEncryptionKeysSection(deps);
    root.innerHTML = `
        <h2>Encryption keys</h2>
        <form id="encryption-keys-form">
            <p class="form-hint">${escapeHtml(INTRO_TEXT)}</p>
            <div class="form-group">
                <label for="encryption-keys-password" class="form-label form-label--required">Your current password</label>
                <input type="password" id="encryption-keys-password" class="form-input" required autocomplete="current-password">
            </div>
            <button type="submit" class="btn btn--primary btn--sm" id="encryption-keys-unlock-btn">Unlock encryption keys</button>
        </form>
        <p id="encryption-keys-message" role="status"></p>
        <button type="button" class="btn btn--danger btn--sm hidden" id="encryption-keys-create-btn">Create new encryption keys</button>
    `;
    const form = root.querySelector('#encryption-keys-form');
    const input = root.querySelector('#encryption-keys-password');
    const unlockBtn = root.querySelector('#encryption-keys-unlock-btn');
    const createBtn = root.querySelector('#encryption-keys-create-btn');
    const message = root.querySelector('#encryption-keys-message');

    controller.onChange((state) => {
        form.classList.toggle('hidden', !state.visible);
        message.textContent = state.message || '';
        createBtn.classList.toggle('hidden', !state.showCreate);
        unlockBtn.disabled = state.busy;
        createBtn.disabled = state.busy;
        root.classList.toggle('hidden', !state.visible && !state.message);
    });

    input.addEventListener('input', () => controller.passwordEdited());
    form.addEventListener('submit', async (event) => {
        event.preventDefault();
        const password = input.value;
        await controller.submitUnlock(password);
        if (!controller.state.showCreate && input.value === password) {
            input.value = '';
        }
    });
    createBtn.addEventListener('click', async () => {
        const password = input.value;
        await controller.confirmCreate(password);
        if (input.value === password) {
            input.value = '';
        }
    });

    await controller.init();
}
