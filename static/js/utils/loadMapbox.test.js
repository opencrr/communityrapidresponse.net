import { test } from 'node:test';
import assert from 'node:assert';
import { loadMapbox } from './loadMapbox.js';

const GL_JS = 'https://api.mapbox.com/mapbox-gl-js/v3.3.0/mapbox-gl.js';
const GL_CSS = 'https://api.mapbox.com/mapbox-gl-js/v3.3.0/mapbox-gl.css';
const DRAW_JS = 'https://api.mapbox.com/mapbox-gl-js/plugins/mapbox-gl-draw/v1.4.3/mapbox-gl-draw.js';

function makeDoc({ failCreate = 0, failAppendTag = null } = {}) {
    const head = { children: [], appended: [], removed: [] };
    let toFail = failCreate;
    head.appendChild = (el) => {
        if (failAppendTag && el.tag === failAppendTag) throw new Error('append failed');
        el.parentNode = head;
        head.children.push(el);
        head.appended.push(el);
    };
    head.removeChild = (el) => {
        head.children = head.children.filter((c) => c !== el);
        head.removed.push(el);
        el.parentNode = null;
    };
    return {
        head,
        createElement(tag) {
            if (toFail > 0) { toFail--; throw new Error('create failed'); }
            return { tag };
        },
        scripts: () => head.appended.filter((e) => e.tag === 'script'),
        links: () => head.appended.filter((e) => e.tag === 'link'),
    };
}

const tick = () => new Promise((r) => setImmediate(r));

test('first call appends GL link and script, resolves true after load', async () => {
    const doc = makeDoc();
    const win = {};
    const p = loadMapbox({ doc, win });
    assert.strictEqual(doc.links().length, 1);
    assert.strictEqual(doc.scripts().length, 1);
    assert.strictEqual(doc.links()[0].href, GL_CSS);
    assert.strictEqual(doc.scripts()[0].src, GL_JS);
    win.mapboxgl = {};
    doc.scripts()[0].onload();
    assert.strictEqual(await p, true);
});

test('later and concurrent calls append nothing more', async () => {
    const doc = makeDoc();
    const win = {};
    const p1 = loadMapbox({ doc, win });
    const p2 = loadMapbox({ doc, win });
    win.mapboxgl = {};
    doc.scripts()[0].onload();
    assert.strictEqual(await p1, true);
    assert.strictEqual(await p2, true);
    assert.strictEqual(await loadMapbox({ doc, win }), true);
    assert.strictEqual(doc.head.appended.length, 2);
});

test('draw tags are appended only after GL loads', async () => {
    const doc = makeDoc();
    const win = {};
    const p = loadMapbox({ draw: true, doc, win });
    assert.strictEqual(doc.scripts().length, 1);
    win.mapboxgl = {};
    doc.scripts()[0].onload();
    await tick();
    assert.strictEqual(doc.scripts().length, 2);
    assert.strictEqual(doc.scripts()[1].src, DRAW_JS);
    win.MapboxDraw = {};
    doc.scripts()[1].onload();
    assert.strictEqual(await p, true);
});

test('load without the global resolves false and removes tags', async () => {
    const doc = makeDoc();
    const win = {};
    const p = loadMapbox({ doc, win });
    doc.scripts()[0].onload();
    assert.strictEqual(await p, false);
    assert.strictEqual(doc.head.children.length, 0);
});

test('script error resolves false and a later call retries', async () => {
    const doc = makeDoc();
    const win = {};
    const p = loadMapbox({ doc, win });
    doc.scripts()[0].onerror();
    assert.strictEqual(await p, false);
    assert.strictEqual(doc.head.children.length, 0);
    const p2 = loadMapbox({ doc, win });
    assert.strictEqual(doc.scripts().length, 2);
    win.mapboxgl = {};
    doc.scripts()[1].onload();
    assert.strictEqual(await p2, true);
});

test('stylesheet error does not settle the result', async () => {
    const doc = makeDoc();
    const win = {};
    let settled = null;
    const p = loadMapbox({ doc, win }).then((v) => { settled = v; return v; });
    const link = doc.links()[0];
    if (link.onerror) link.onerror();
    await tick();
    assert.strictEqual(settled, null);
    win.mapboxgl = {};
    doc.scripts()[0].onload();
    assert.strictEqual(await p, true);
});

test('draw failure does not drop the GL cache', async () => {
    const doc = makeDoc();
    const win = {};
    const p = loadMapbox({ draw: true, doc, win });
    win.mapboxgl = {};
    doc.scripts()[0].onload();
    await tick();
    doc.scripts()[1].onerror();
    assert.strictEqual(await p, false);
    assert.strictEqual(await loadMapbox({ doc, win }), true);
    assert.strictEqual(doc.scripts().length, 2);
});

test('separate windows do not share state', async () => {
    const doc = makeDoc();
    const w1 = {};
    const w2 = {};
    loadMapbox({ doc, win: w1 });
    loadMapbox({ doc, win: w2 });
    assert.strictEqual(doc.scripts().length, 2);
});

test('nothing is appended when the global already exists', async () => {
    const doc = makeDoc();
    const win = { mapboxgl: {} };
    assert.strictEqual(await loadMapbox({ doc, win }), true);
    assert.strictEqual(doc.head.appended.length, 0);
});

test('no arguments in Node resolves false', async () => {
    assert.strictEqual(await loadMapbox(), false);
});

test('createElement throwing resolves false and a later call retries', async () => {
    const doc = makeDoc({ failCreate: 1 });
    const win = {};
    assert.strictEqual(await loadMapbox({ doc, win }), false);
    assert.strictEqual(doc.head.appended.length, 0);
    const p = loadMapbox({ doc, win });
    assert.strictEqual(doc.scripts().length, 1);
    win.mapboxgl = {};
    doc.scripts()[0].onload();
    assert.strictEqual(await p, true);
});

test('createElement throwing for Draw resolves false and retries Draw', async () => {
    const doc = makeDoc();
    const win = { mapboxgl: {} };
    doc.createElement = ((orig) => {
        let n = 0;
        return (tag) => { if (++n === 1) throw new Error('boom'); return orig(tag); };
    })(doc.createElement);
    assert.strictEqual(await loadMapbox({ draw: true, doc, win }), false);
    const p = loadMapbox({ draw: true, doc, win });
    await tick();
    assert.strictEqual(doc.scripts().length, 1);
    win.MapboxDraw = {};
    doc.scripts()[0].onload();
    assert.strictEqual(await p, true);
});

test('script append throwing removes the link and a later call retries', async () => {
    const doc = makeDoc({ failAppendTag: 'script' });
    const win = {};
    assert.strictEqual(await loadMapbox({ doc, win }), false);
    assert.strictEqual(doc.head.children.length, 0);
    assert.strictEqual(doc.head.removed.length, 1);
    const orig = doc.head.appendChild;
    doc.head.appendChild = (el) => {
        el.parentNode = doc.head;
        doc.head.children.push(el);
        doc.head.appended.push(el);
    };
    const p = loadMapbox({ doc, win });
    assert.strictEqual(doc.scripts().length, 1);
    win.mapboxgl = {};
    doc.scripts()[0].onload();
    assert.strictEqual(await p, true);
    assert.ok(orig);
});
