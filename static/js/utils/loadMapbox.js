/**
 * Loads Mapbox GL JS (and optionally the Draw plugin) on demand, so visitors
 * who never open a page with a map never contact api.mapbox.com.
 */

const GL_VERSION = 'v3.3.0';
const DRAW_VERSION = 'v1.4.3';

const LIBRARIES = {
    gl: {
        css: `https://api.mapbox.com/mapbox-gl-js/${GL_VERSION}/mapbox-gl.css`,
        js: `https://api.mapbox.com/mapbox-gl-js/${GL_VERSION}/mapbox-gl.js`,
        global: 'mapboxgl',
    },
    draw: {
        css: `https://api.mapbox.com/mapbox-gl-js/plugins/mapbox-gl-draw/${DRAW_VERSION}/mapbox-gl-draw.css`,
        js: `https://api.mapbox.com/mapbox-gl-js/plugins/mapbox-gl-draw/${DRAW_VERSION}/mapbox-gl-draw.js`,
        global: 'MapboxDraw',
    },
};

// One cached promise per library, per window.
const caches = new WeakMap();

function removeElement(el) {
    try {
        if (el.parentNode && el.parentNode.removeChild) {
            el.parentNode.removeChild(el);
        } else if (el.remove) {
            el.remove();
        }
    } catch (e) {
        // Nothing more to clean up.
    }
}

function loadLibrary(key, doc, win) {
    const lib = LIBRARIES[key];
    if (win[lib.global]) return Promise.resolve(true);

    let cache = caches.get(win);
    if (!cache) {
        cache = {};
        caches.set(win, cache);
    }
    if (cache[key]) return cache[key];

    const appended = [];
    const promise = new Promise((resolve) => {
        const fail = () => {
            appended.forEach(removeElement);
            resolve(false);
        };
        try {
            const link = doc.createElement('link');
            link.rel = 'stylesheet';
            link.href = lib.css;
            const script = doc.createElement('script');
            script.src = lib.js;
            script.onload = () => resolve(Boolean(win[lib.global]));
            script.onerror = fail;
            appended.push(link);
            doc.head.appendChild(link);
            appended.push(script);
            doc.head.appendChild(script);
        } catch (e) {
            fail();
        }
    });
    cache[key] = promise;

    promise.then((ok) => {
        if (ok) return;
        appended.forEach(removeElement);
        if (cache[key] === promise) delete cache[key];
    });
    return promise;
}

/**
 * @param {Object} [options]
 * @param {boolean} [options.draw=false] - Also load the Mapbox Draw plugin
 * @returns {Promise<boolean>} true when everything requested is available
 */
export async function loadMapbox({
    draw = false,
    doc = globalThis.document,
    win = globalThis.window,
} = {}) {
    if (!doc || !win) return false;
    try {
        if (!(await loadLibrary('gl', doc, win))) return false;
        if (draw && !(await loadLibrary('draw', doc, win))) return false;
        return true;
    } catch (e) {
        return false;
    }
}

export default loadMapbox;
