/**
 * Join page: opened from an invite link (/join#<token>, captured at startup).
 */

import { joinViaLink } from '../api/groups.js';
import { navigate } from '../app.js';
import toast from '../components/toast.js';
import { takePendingJoin, parseInviteToken, joinAndOpen, joinErrorMessage } from '../utils/inviteLink.js';

export async function render(container) {
    let token = takePendingJoin();

    container.innerHTML = `
        <div class="page page--centered">
            <div class="auth-page">
                <div class="card">
                    <div class="card__header">
                        <h1 class="card__title">Join a group</h1>
                    </div>
                    <div class="card__body">
                        <p>You've been invited to join a group on Community Rapid Response.</p>
                        ${token ? '' : `
                            <div class="form-group">
                                <label class="form-label" for="join-link-input">Invite link or code</label>
                                <input type="text" class="form-input" id="join-link-input" autocomplete="off">
                            </div>
                        `}
                        <button class="btn btn--primary" id="join-group-btn">Join group</button>
                    </div>
                </div>
            </div>
        </div>
    `;

    const btn = container.querySelector('#join-group-btn');
    btn.addEventListener('click', async () => {
        let t = token;
        if (!t) {
            t = parseInviteToken(container.querySelector('#join-link-input')?.value);
            if (!t) {
                toast.error('Please enter an invite link or code');
                return;
            }
        }
        btn.disabled = true;
        try {
            await joinAndOpen(t, { joinViaLink, navigate });
            toast.success('You have joined the group!');
        } catch (error) {
            toast.error(joinErrorMessage(error));
            if (error?.data?.error === 'already_member') {
                navigate('/groups');
                return;
            }
            btn.disabled = false;
        }
    });
}

export default { render };
