/**
 * A minimal in-memory stand-in for indexedDB, enough for keyManager.js. Transactions run one at a
 * time, and the requests of a transaction run in order, so a read-then-write inside one transaction
 * is atomic as it is in a browser. Test helper only.
 */
export function installFakeIndexedDB() {
    const data = new Map();
    let chain = Promise.resolve();

    function transaction() {
        const tx = { queue: [], oncomplete: null, onerror: null, onabort: null, error: null };
        const request = (run) => {
            const req = { result: undefined, onsuccess: null, onerror: null };
            tx.queue.push(() => run(req));
            return req;
        };
        tx.objectStore = () => ({
            get: (id) => request((req) => {
                req.result = data.get(id);
                if (req.onsuccess) req.onsuccess();
            }),
            put: (value) => request((req) => {
                data.set(value.id, value);
                if (req.onsuccess) req.onsuccess();
            }),
            delete: (id) => request((req) => {
                data.delete(id);
                if (req.onsuccess) req.onsuccess();
            }),
        });
        const done = chain.then(async () => {
            while (tx.queue.length) {
                tx.queue.shift()();
                await Promise.resolve();
            }
            if (tx.oncomplete) tx.oncomplete();
        });
        chain = done.catch(() => {});
        return tx;
    }

    globalThis.indexedDB = {
        open() {
            const req = { result: null, onsuccess: null, onerror: null, onupgradeneeded: null };
            queueMicrotask(() => {
                req.result = {
                    objectStoreNames: { contains: () => true },
                    createObjectStore() {},
                    transaction,
                };
                if (req.onsuccess) req.onsuccess();
            });
            return req;
        },
    };

    return {
        data,
        reset() {
            data.clear();
        },
    };
}
