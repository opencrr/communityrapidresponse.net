const cache = new WeakMap();

function getCache(win) {
    if (!cache.has(win)) {
        cache.set(win, { gl: null, draw: null });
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

    const promise = new Promise((resolve) => {
        const link = doc.createElement('link');
        link.href = 'https://api.mapbox.com/mapbox-gl-js/v3.3.0/mapbox-gl.css';
        link.rel = 'stylesheet';
        doc.head.appendChild(link);

        const script = doc.createElement('script');
        script.src = 'https://api.mapbox.com/mapbox-gl-js/v3.3.0/mapbox-gl.js';
        script.onload = () => {
            if (win.mapboxgl) {
                resolve(true);
            } else {
                removeGL(doc);
                cache.delete(win);
                resolve(false);
            }
        };
        script.onerror = () => {
            removeGL(doc);
            cache.delete(win);
            resolve(false);
        };
        doc.head.appendChild(script);
    });

    cacheForWin.gl = promise;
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

    const promise = new Promise((resolve) => {
        const link = doc.createElement('link');
        link.href = 'https://api.mapbox.com/mapbox-gl-js/plugins/mapbox-gl-draw/v1.4.3/mapbox-gl-draw.css';
        link.rel = 'stylesheet';
        doc.head.appendChild(link);

        const script = doc.createElement('script');
        script.src = 'https://api.mapbox.com/mapbox-gl-js/plugins/mapbox-gl-draw/v1.4.3/mapbox-gl-draw.js';
        script.onload = () => {
            if (win.MapboxDraw) {
                resolve(true);
            } else {
                removeDraw(doc);
                cache.delete(win);
                resolve(false);
            }
        };
        script.onerror = () => {
            removeDraw(doc);
            cache.delete(win);
            resolve(false);
        };
        doc.head.appendChild(script);
    });

    cacheForWin.draw = promise;
    return promise;
}

function removeGL(doc) {
    const links = Array.from(doc.querySelectorAll('link'));
    links.forEach(link => {
        if (link.href && link.href.includes('mapbox-gl.css')) {
            link.remove();
        }
    });

    const scripts = Array.from(doc.querySelectorAll('script'));
    scripts.forEach(script => {
        if (script.src && script.src.includes('mapbox-gl.js') && !script.src.includes('/draw/')) {
            script.remove();
        }
    });
}

function removeDraw(doc) {
    const links = Array.from(doc.querySelectorAll('link'));
    links.forEach(link => {
        if (link.href && link.href.includes('mapbox-gl-draw.css')) {
            link.remove();
        }
    });

    const scripts = Array.from(doc.querySelectorAll('script'));
    scripts.forEach(script => {
        if (script.src && script.src.includes('mapbox-gl-draw.js')) {
            script.remove();
        }
    });
}
