/**
 * In-process SMTP sink for Playwright specs that need real emails (verification and
 * password-reset links). Point the app at it with EMAIL_ENABLED=true EMAIL_BACKEND=smtp
 * SMTP_HOST=127.0.0.1 SMTP_PORT=<port>. Speaks just enough plain SMTP for Go's
 * net/smtp.SendMail (no STARTTLS, no AUTH).
 */
import net from 'node:net';

export async function startMailSink(port = Number(process.env.SMTP_SINK_PORT || 2525)) {
    const messages = [];

    const server = net.createServer((socket) => {
        let buffer = '';
        let inData = false;
        let rcpt = [];
        socket.write('220 mail-sink ESMTP\r\n');

        socket.on('data', (chunk) => {
            buffer += chunk.toString('utf8');
            for (;;) {
                if (inData) {
                    const end = buffer.indexOf('\r\n.\r\n');
                    if (end === -1) return;
                    const raw = buffer.slice(0, end).replace(/^\.\./gm, '.');
                    buffer = buffer.slice(end + 5);
                    inData = false;
                    messages.push({ to: rcpt, raw, receivedAt: Date.now() });
                    rcpt = [];
                    socket.write('250 OK\r\n');
                    continue;
                }
                const eol = buffer.indexOf('\r\n');
                if (eol === -1) return;
                const line = buffer.slice(0, eol);
                buffer = buffer.slice(eol + 2);
                const verb = line.slice(0, 4).toUpperCase();
                if (verb === 'EHLO' || verb === 'HELO') {
                    socket.write('250 mail-sink\r\n');
                } else if (verb === 'RCPT') {
                    rcpt.push(line.replace(/^RCPT TO:\s*<?([^>]*)>?.*$/i, '$1').toLowerCase());
                    socket.write('250 OK\r\n');
                } else if (verb === 'DATA') {
                    inData = true;
                    socket.write('354 End data with <CR><LF>.<CR><LF>\r\n');
                } else if (verb === 'QUIT') {
                    socket.end('221 Bye\r\n');
                    return;
                } else {
                    socket.write('250 OK\r\n');
                }
            }
        });
        socket.on('error', () => {});
    });

    await new Promise((resolve, reject) => {
        server.once('error', reject);
        server.listen(port, '127.0.0.1', resolve);
    });

    return {
        /**
         * Wait for the first message to `to` received after `since` whose body matches
         * `pattern`; resolves to the first capture group (or the whole match).
         */
        async waitFor(to, pattern, { since = 0, timeout = 15000 } = {}) {
            const deadline = Date.now() + timeout;
            while (Date.now() < deadline) {
                for (const msg of messages) {
                    if (msg.receivedAt < since || !msg.to.includes(to.toLowerCase())) continue;
                    const match = msg.raw.match(pattern);
                    if (match) return match[1] ?? match[0];
                }
                await new Promise((r) => setTimeout(r, 200));
            }
            throw new Error(
                `No email to ${to} matching ${pattern} within ${timeout}ms. Is the app running with ` +
                `EMAIL_ENABLED=true EMAIL_BACKEND=smtp SMTP_HOST=127.0.0.1 SMTP_PORT=${port}?`
            );
        },
        close() {
            return new Promise((resolve) => server.close(() => resolve()));
        },
    };
}
