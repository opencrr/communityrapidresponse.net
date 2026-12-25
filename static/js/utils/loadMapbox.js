const cache = new WeakMap();

function getCache(win) {
    if (!cache.has(win)) {
        cache.set(win, { gl: null, draw: null, glElements: null, drawElements: null });
    }
    return cache.get(win);
}

export async function loadMapbox({ draw = false, doc = globalThis.document, win = globalThis.window } = {}) {
    if (!doc || !win) {
        return false;
    }

    try {
        const result = await loadGL(doc, win);
        if (!result) {
            return false;
        }

        if (draw) {
            const drawResult = await loadDraw(doc, win);
            return drawResult;
        }

        return true;
    } catch (error) {
        return false;
    }
}

function loadGL(doc, win) {
    if (win.mapboxgl) {
        return Promise.resolve(true);
    }

    const cacheForWin = getCache(win);
    if (cacheForWin.gl) {
        return cacheForWin.gl;
    }

    let syncError = false;
    const promise = new Promise((resolve) => {
        const link = doc.createElement('link');
        link.href = 'https://api.mapbox.com/mapbox-gl-js/v3.3.0/mapbox-gl.css';
        link.rel = 'stylesheet';

        const script = doc.createElement('script');
        script.src = 'https://api.mapbox.com/mapbox-gl-js/v3.3.0/mapbox-gl.js';

        // Store references before insertion
        cacheForWin.glElements = { link, script };

        try {
            doc.head.appendChild(link);
            doc.head.appendChild(script);
        } catch (error) {
            // If appendChild throws, clean up and reset
            removeGL(doc, win);
            cacheForWin.gl = null;
            cacheForWin.glElements = null;
            syncError = true;
            resolve(false);
            return;
        }

        script.onload = () => {
            if (win.mapboxgl) {
                resolve(true);
            } else {
                removeGL(doc, win);
                const cacheEntry = getCache(win);
                cacheEntry.gl = null;
                cacheEntry.glElements = null;
                resolve(false);
            }
        };
        script.onerror = () => {
            removeGL(doc, win);
            const cacheEntry = getCache(win);
            cacheEntry.gl = null;
            cacheEntry.glElements = null;
            resolve(false);
        };
    });

    // Only cache if no synchronous error occurred
    if (!syncError) {
        cacheForWin.gl = promise;
    }
    return promise;
}

function loadDraw(doc, win) {
    if (win.MapboxDraw) {
        return Promise.resolve(true);
    }

    const cacheForWin = getCache(win);
    if (cacheForWin.draw) {
        return cacheForWin.draw;
    }

    let syncError = false;
    const promise = new Promise((resolve) => {
        const link = doc.createElement('link');
        link.href = 'https://api.mapbox.com/mapbox-gl-js/plugins/mapbox-gl-draw/v1.4.3/mapbox-gl-draw.css';
        link.rel = 'stylesheet';

        const script = doc.createElement('script');
        script.src = 'https://api.mapbox.com/mapbox-gl-js/plugins/mapbox-gl-draw/v1.4.3/mapbox-gl-draw.js';

        // Store references before insertion
        cacheForWin.drawElements = { link, script };

        try {
            doc.head.appendChild(link);
            doc.head.appendChild(script);
        } catch (error) {
            // If appendChild throws, clean up and reset
            removeDraw(doc, win);
            cacheForWin.draw = null;
            cacheForWin.drawElements = null;
            syncError = true;
            resolve(false);
            return;
        }

        script.onload = () => {
            if (win.MapboxDraw) {
                resolve(true);
            } else {
                removeDraw(doc, win);
                const cacheEntry = getCache(win);
                cacheEntry.draw = null;
                cacheEntry.drawElements = null;
                resolve(false);
            }
        };
        script.onerror = () => {
            removeDraw(doc, win);
            const cacheEntry = getCache(win);
            cacheEntry.draw = null;
            cacheEntry.drawElements = null;
            resolve(false);
        };
    });

    // Only cache if no synchronous error occurred
    if (!syncError) {
        cacheForWin.draw = promise;
    }
    return promise;
}

function removeGL(doc, win) {
    const cacheEntry = getCache(win);
    if (cacheEntry.glElements) {
        cacheEntry.glElements.link?.remove();
        cacheEntry.glElements.script?.remove();
    }
}

function removeDraw(doc, win) {
    const cacheEntry = getCache(win);
    if (cacheEntry.drawElements) {
        cacheEntry.drawElements.link?.remove();
        cacheEntry.drawElements.script?.remove();
    }
}
