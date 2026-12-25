/**
 * Minimal stand-in for the nginx `web` service, for running Playwright without Docker
 * (CI's playwright job). Serves /static and /templates from the repo, falls back to
 * templates/index.html for SPA routes, and proxies /api/ and /health to the Go app.
 * index.html is served with its hashed static/dist bundle references pointed at the
 * source modules (static/js/app.js, static/css/main.css), so tests exercise the working
 * tree without running `just build-frontend`.
 *
 *   WEB_PORT (default 3000)  APP_URL (default http://127.0.0.1:8080)
 */
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const port = Number(process.env.WEB_PORT || 3000);
const app = new URL(process.env.APP_URL || 'http://127.0.0.1:8080');

const types = {
    '.html': 'text/html; charset=utf-8',
    '.js': 'application/javascript; charset=utf-8',
    '.mjs': 'application/javascript; charset=utf-8',
    '.css': 'text/css; charset=utf-8',
    '.json': 'application/json',
    '.svg': 'image/svg+xml',
    '.png': 'image/png',
    '.ico': 'image/x-icon',
    '.woff2': 'font/woff2',
    '.map': 'application/json',
};

function proxy(req, res) {
    const upstream = http.request({
        hostname: app.hostname,
        port: app.port,
        path: req.url,
        method: req.method,
        headers: { ...req.headers, 'x-real-ip': req.socket.remoteAddress },
    }, (up) => {
        res.writeHead(up.statusCode, up.headers);
        up.pipe(res);
    });
    upstream.on('error', () => {
        res.writeHead(502);
        res.end('bad gateway');
    });
    req.pipe(upstream);
}

function sendIndex(res) {
    const html = fs.readFileSync(path.join(root, 'templates/index.html'), 'utf8')
        .replace(/\/static\/dist\/app-[^"]+\.js/, '/static/js/app.js')
        .replace(/\/static\/dist\/main-[^"]+\.css/, '/static/css/main.css');
    res.writeHead(200, { 'Content-Type': types['.html'], 'Cache-Control': 'no-store' });
    res.end(html);
}

function sendFile(res, file) {
    res.writeHead(200, {
        'Content-Type': types[path.extname(file)] || 'application/octet-stream',
        'Cache-Control': 'no-store',
    });
    fs.createReadStream(file).pipe(res);
}

http.createServer((req, res) => {
    const pathname = decodeURIComponent(new URL(req.url, 'http://x').pathname);
    if (pathname.startsWith('/api/') || pathname === '/health') {
        proxy(req, res);
        return;
    }
    if (pathname === '/templates/index.html') {
        sendIndex(res);
        return;
    }
    if (pathname.startsWith('/static/') || pathname.startsWith('/templates/')) {
        const file = path.join(root, path.normalize(pathname));
        if (file.startsWith(root + path.sep) && fs.existsSync(file) && fs.statSync(file).isFile()) {
            sendFile(res, file);
        } else {
            res.writeHead(404);
            res.end('not found');
        }
        return;
    }
    sendIndex(res);
}).listen(port, '127.0.0.1', () => {
    console.log(`serving on http://localhost:${port}, proxying API to ${app.href}`);
});
