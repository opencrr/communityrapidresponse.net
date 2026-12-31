/**
 * Undecryptable-key report -> peer re-wrap -> recovery (Security #23 / S36).
 *
 * NOT RUN by the authoring agent (no MariaDB/docker in the worker environment,
 * and CI does not run tests/playwright). A human must run this before merge.
 *
 * Requires the dev stack (`just seed-fixtures`, app on :3000) and docker compose
 * access to the DB container, because the test corrupts a wrapped DEK directly in
 * the database. Override the DB command with E2E_DB_CMD if needed, e.g.
 *   E2E_DB_CMD="docker compose exec -T db mariadb -u root -prootpassword communityrapidresponse"
 *
 * The test arranges and cleans up its own state:
 *   1. alice and bob log in through the UI (this generates and uploads their keypairs).
 *   2. alice creates a restricted ("member" tier) chat in Seattle Mutual Aid through the
 *      UI, which wraps a fresh DEK for both alice and bob.
 *   3. bob's encrypted_secret_keys.wrapped_dek is corrupted in the DB (the public key is
 *      untouched because the server filters invalid public keys).
 *   4. bob opens the group: the real report-undecryptable call flags his row and the
 *      "access is being restored" toast is shown; no decrypted link is displayed.
 *   5. alice logs in on a fresh context; login runs checkAndPerformRekeys, which re-wraps
 *      the DEK for bob via the real /encryption/rekey endpoint.
 *   6. bob reloads and now sees the decrypted invite link.
 */
import { test, expect } from '@playwright/test';
import { execFileSync } from 'node:child_process';
import { login } from './helpers.js';

const GROUP_URL = '/groups/group-seattle-ma';
const PASSWORD = 'password';
const RUN_ID = Date.now().toString(36);
const CHAT_NAME = `Undecryptable E2E ${RUN_ID}`;
const INVITE_LINK = `https://signal.group/#e2e-undecryptable-${RUN_ID}`;
const REPORT_URL = '**/api/v1/encryption/report-undecryptable';
const RESTORING_TOAST = /access is being restored/i;

function dbCommand() {
    if (process.env.E2E_DB_CMD) {
        const parts = process.env.E2E_DB_CMD.split(/\s+/).filter(Boolean);
        return [parts[0], parts.slice(1)];
    }
    return ['docker', ['compose', 'exec', '-T', 'db', 'mariadb', '-u', 'root', '-prootpassword', 'communityrapidresponse']];
}

function runSql(sql) {
    const [cmd, args] = dbCommand();
    return execFileSync(cmd, [...args, '-N', '-e', sql], { encoding: 'utf8' }).trim();
}

const SECRET_ID_SQL = `SELECT s.id FROM encrypted_secrets s JOIN signal_groups sg ON sg.id = s.signal_group_id WHERE sg.group_name = '${CHAT_NAME}'`;
// Bob's key in the current version of the chat's secret.
const BOB_CURRENT_KEY_SQL =
    `user_id = 'user-bob' AND secret_id IN (${SECRET_ID_SQL}) ` +
    `AND version = (SELECT v.version FROM encrypted_secret_versions v ` +
    `WHERE v.secret_id = encrypted_secret_keys.secret_id AND v.state = 'current')`;

function corruptBobWrappedDek() {
    runSql(
        `UPDATE encrypted_secret_keys SET wrapped_dek = 'AAAAcorruptedwrappeddek', rekey_needed = FALSE, ` +
        `wrap_revision = NEXTVAL(wrap_revision_seq) WHERE ${BOB_CURRENT_KEY_SQL}`
    );
}

function bobRowState() {
    return runSql(
        `SELECT rekey_needed, wrapped_dek FROM encrypted_secret_keys WHERE ${BOB_CURRENT_KEY_SQL}`
    );
}

function cleanup() {
    runSql(`DELETE FROM encrypted_secrets WHERE signal_group_id IN (SELECT id FROM signal_groups WHERE group_name = '${CHAT_NAME}')`);
    runSql(`DELETE FROM signal_groups WHERE group_name = '${CHAT_NAME}'`);
}

async function createContextPage(browser) {
    const context = await browser.newContext();
    const page = await context.newPage();
    return { context, page };
}

test.describe.serial('Undecryptable key report and recovery', () => {
    let bobCtx;
    let bobPage;
    let aliceCtx;

    test.beforeAll(async ({ browser }) => {
        // Keys are created on first UI login, so both users must log in before the chat is created.
        ({ context: bobCtx, page: bobPage } = await createContextPage(browser));
        await login(bobPage, 'bob@test.com', PASSWORD);

        ({ context: aliceCtx } = await createContextPage(browser));
        const alicePage = aliceCtx.pages()[0];
        await login(alicePage, 'alice@test.com', PASSWORD);

        // alice creates a member-tier chat; the UI wraps the DEK for every entitled member with a key.
        await alicePage.goto(GROUP_URL);
        await alicePage.getByRole('button', { name: '+ Create Signal Group' }).click();
        await alicePage.fill('#sg-name', CHAT_NAME);
        await alicePage.check('input[name="sg-access-tier"][value="member"]');
        await alicePage.fill('#sg-invite-link', INVITE_LINK);
        const created = alicePage.waitForResponse(
            (r) => r.url().includes('/signal-groups') && r.request().method() === 'POST'
        );
        await alicePage.getByRole('button', { name: 'Create', exact: true }).click();
        expect((await created).ok()).toBeTruthy();

        // Sanity: alice can read the chat herself, so the secret was created with a usable wrapped key.
        const aliceCard = alicePage.locator('.group-card', { hasText: CHAT_NAME });
        await expect(aliceCard.locator('.group-invite__link')).toHaveText(INVITE_LINK);

        // The secret must be wrapped for both alice and bob before we corrupt bob's key.
        expect(runSql(`SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id IN (${SECRET_ID_SQL})`)).not.toBe('0');
        expect(bobRowState()).not.toBe('');

        corruptBobWrappedDek();
    });

    test.afterAll(async () => {
        cleanup();
        await bobCtx?.close();
        await aliceCtx?.close();
    });

    test('corrupted key is reported once, toast shown, then peer re-wrap restores access', async ({ browser }) => {
        // bob opens the group: decrypt fails, the real report call flags his row.
        const reportResponse = bobPage.waitForResponse(REPORT_URL);
        await bobPage.goto(GROUP_URL);
        const report = await reportResponse;
        expect(report.status()).toBe(200);
        expect(await report.json()).toEqual({ flagged: true });

        await expect(bobPage.locator('.toast', { hasText: RESTORING_TOAST })).toBeVisible();
        const bobCard = bobPage.locator('.group-card', { hasText: CHAT_NAME });
        await expect(bobCard).toBeVisible();
        await expect(bobCard.locator('.group-invite__link')).toHaveCount(0);

        // The server flagged the row for rekey.
        expect(bobRowState().split('\t')[0]).toBe('1');

        // A different recipient logs in on a fresh context; login triggers checkAndPerformRekeys.
        const { context: aliceFresh, page: alicePage } = await createContextPage(browser);
        try {
            const rekeyResponse = alicePage.waitForResponse(
                (r) => r.url().includes('/api/v1/encryption/rekey') && r.request().method() === 'POST'
            );
            await login(alicePage, 'alice@test.com', PASSWORD);
            const rekey = await rekeyResponse;
            expect(rekey.ok()).toBeTruthy();
        } finally {
            await aliceFresh.close();
        }

        // bob's wrapped key was replaced and the flag cleared by the real re-wrap.
        expect(bobRowState()).toMatch(/^0\t(?!AAAAcorruptedwrappeddek)/);

        // bob can now decrypt the actual invite link.
        await bobPage.goto(GROUP_URL);
        const recoveredCard = bobPage.locator('.group-card', { hasText: CHAT_NAME });
        await expect(recoveredCard.locator('.group-invite__link')).toHaveText(INVITE_LINK);
        await expect(bobPage.locator('.toast', { hasText: RESTORING_TOAST })).toHaveCount(0);
    });

    test('in-app navigation does not report the same secret twice', async () => {
        corruptBobWrappedDek();

        let reportCount = 0;
        bobPage.on('request', (req) => {
            if (req.method() === 'POST' && req.url().includes('/api/v1/encryption/report-undecryptable')) {
                reportCount += 1;
            }
        });

        // Start from a single document load, then only navigate through the SPA router (link clicks),
        // so the module-level "reported this session" set survives between visits.
        const firstReport = bobPage.waitForResponse(REPORT_URL);
        await bobPage.goto('/groups');
        await bobPage.locator('a.group-card[data-group-id="group-seattle-ma"]').click();
        await bobPage.waitForURL('**' + GROUP_URL);
        expect((await firstReport).status()).toBe(200);
        await expect(bobPage.locator('.toast', { hasText: RESTORING_TOAST })).toBeVisible();
        await expect(bobPage.locator('.group-card', { hasText: CHAT_NAME })).toBeVisible();
        expect(reportCount).toBe(1);

        // Leave the group page and come back via in-app links only.
        await bobPage.locator('a.header__nav-link[href="/groups"]').click();
        await bobPage.waitForURL('**/groups');
        await bobPage.locator('a.group-card[data-group-id="group-seattle-ma"]').click();
        await bobPage.waitForURL('**' + GROUP_URL);
        await expect(bobPage.locator('.group-card', { hasText: CHAT_NAME })).toBeVisible();
        // Let the (failing) decrypt attempt for the second visit finish before counting.
        await expect(bobPage.locator('.group-card', { hasText: CHAT_NAME }).locator('.group-invite__status')).toBeVisible();

        expect(reportCount).toBe(1);
    });
});
