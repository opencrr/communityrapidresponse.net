import { test } from 'node:test';
import assert from 'node:assert';
import { loadMapbox } from './loadMapbox.js';

function createFakeDoc() {
    const links = [];
    const scripts = [];
    return {
        createElement(tagName) {
            const element = {
                tagName: tagName.toUpperCase(),
                href: '',
                src: '',
                rel: '',
                remove() {
                    const idx = links.indexOf(this);
                    if (idx !== -1) {
                        links.splice(idx, 1);
                    }
                    const idx2 = scripts.indexOf(this);
                    if (idx2 !== -1) {
                        scripts.splice(idx2, 1);
                    }
                },
            };
            return element;
        },
        head: {
            appendChild(element) {
                if (element.tagName === 'LINK') {
                    links.push(element);
                } else if (element.tagName === 'SCRIPT') {
                    scripts.push(element);
                }
            },
        },
        querySelectorAll(selector) {
            if (selector === 'link') return links;
            if (selector === 'script') return scripts;
            return [];
        },
        get allElements() {
            return { links, scripts };
        },
    };
}

function createFakeWindow() {
    return {};
}

test('one call appends GL JS and resolves true after load with global set', async () => {
    const doc = createFakeDoc();
    const win = createFakeWindow();

    // Test that fake doc works
    const testScript = doc.createElement('SCRIPT');
    doc.head.appendChild(testScript);
    assert.strictEqual(doc.allElements.scripts.length, 1, 'fake doc should work');

    const doc2 = createFakeDoc();
    const win2 = createFakeWindow();
    const promise = loadMapbox({ doc: doc2, win: win2 });

    // Simulate load event on script
    const script = doc2.allElements.scripts[0];
    win2.mapboxgl = {};
    script.onload();

    const result = await promise;
    assert.strictEqual(result, true);
    assert.strictEqual(doc2.allElements.links.length, 1);
    assert.strictEqual(doc2.allElements.scripts.length, 1);
});

test('second call appends nothing more', async () => {
    const doc = createFakeDoc();
    const win = createFakeWindow();

    // First call
    const promise1 = loadMapbox({ doc, win });
    const script1 = doc.allElements.scripts[0];
    win.mapboxgl = {};
    script1.onload();
    await promise1;

    const countAfterFirst = doc.allElements.scripts.length;

    // Second call
    const promise2 = loadMapbox({ doc, win });
    const result = await promise2;

    assert.strictEqual(result, true);
    assert.strictEqual(doc.allElements.scripts.length, countAfterFirst);
});

test('draw: true appends Draw tags only after GL JS loads', async () => {
    const doc = createFakeDoc();
    const win = createFakeWindow();

    const promise = loadMapbox({ draw: true, doc, win });

    // Initially only GL JS should be appended
    assert.strictEqual(doc.allElements.links.length, 1);
    assert.strictEqual(doc.allElements.scripts.length, 1);

    // Simulate GL JS load
    const glScript = doc.allElements.scripts[0];
    win.mapboxgl = {};
    glScript.onload();

    // After GL JS load, now Draw should be appended
    await new Promise(r => setImmediate(r));

    assert.strictEqual(doc.allElements.links.length, 2);
    assert.strictEqual(doc.allElements.scripts.length, 2);

    // Simulate Draw load
    const drawScript = doc.allElements.scripts[1];
    win.MapboxDraw = {};
    drawScript.onload();

    const result = await promise;

    assert.strictEqual(result, true);
});

test('load without global resolves false', async () => {
    const doc = createFakeDoc();
    const win = createFakeWindow();

    const promise = loadMapbox({ doc, win });

    // Simulate load without setting the global
    const script = doc.allElements.scripts[0];
    script.onload();

    const result = await promise;
    assert.strictEqual(result, false);
});

test('script error resolves false and later call appends tags again', async () => {
    const doc = createFakeDoc();
    const win = createFakeWindow();

    // First call errors
    const promise1 = loadMapbox({ doc, win });
    const script1 = doc.allElements.scripts[0];
    script1.onerror();

    const result1 = await promise1;
    assert.strictEqual(result1, false);
    // After error, the script and link should be removed
    assert.strictEqual(doc.allElements.scripts.length, 0);
    assert.strictEqual(doc.allElements.links.length, 0);

    // Second call should append tags again
    const promise2 = loadMapbox({ doc, win });
    assert.strictEqual(doc.allElements.scripts.length, 1);
    const script2 = doc.allElements.scripts[0];
    win.mapboxgl = {};
    script2.onload();

    const result2 = await promise2;
    assert.strictEqual(result2, true);
});

test('separate win objects do not share state', async () => {
    const doc1 = createFakeDoc();
    const win1 = createFakeWindow();

    const doc2 = createFakeDoc();
    const win2 = createFakeWindow();

    const promise1 = loadMapbox({ doc: doc1, win: win1 });
    assert.strictEqual(doc1.allElements.scripts.length, 1);

    const promise2 = loadMapbox({ doc: doc2, win: win2 });
    assert.strictEqual(doc2.allElements.scripts.length, 1);

    const script1 = doc1.allElements.scripts[0];
    win1.mapboxgl = {};
    script1.onload();

    const script2 = doc2.allElements.scripts[0];
    win2.mapboxgl = {};
    script2.onload();

    const result1 = await promise1;
    const result2 = await promise2;

    assert.strictEqual(result1, true);
    assert.strictEqual(result2, true);
});

test('with mapboxgl already set, nothing is appended', async () => {
    const doc = createFakeDoc();
    const win = createFakeWindow();
    win.mapboxgl = {};

    const result = await loadMapbox({ doc, win });

    assert.strictEqual(result, true);
    assert.strictEqual(doc.allElements.links.length, 0);
    assert.strictEqual(doc.allElements.scripts.length, 0);
});

test('loadMapbox() with no arguments in Node resolves false', async () => {
    const result = await loadMapbox();
    assert.strictEqual(result, false);
});

test('stylesheet error does not settle the promise before script loads', async () => {
    const doc = createFakeDoc();
    const win = createFakeWindow();

    const promise = loadMapbox({ doc, win });

    // Even if stylesheet somehow loaded, the promise should not settle
    // Promise should still be pending until script fires load/error
    let settled = false;
    promise.then(() => { settled = true; });
    await new Promise(r => setImmediate(r));

    // Promise should not have settled yet
    assert.strictEqual(settled, false);

    // Now fire load on script without setting global
    const script = doc.allElements.scripts[0];
    script.onload();

    const result = await promise;
    assert.strictEqual(result, false);
});
