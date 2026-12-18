// GGUF detail-shell store — R909 follow-up.
//
// The legacy GGUF renderer supplies already-built chrome (header/tabs HTML) and
// the keyed pane payload (About sections or generic HTML blocks); Preact keeps
// the persistent panel root and renders the blocks. The store has no network or
// server-state logic: GgufModule remains the owner of server state.
export function createGgufDetailStore() {
    let state = null;
    const listeners = new Set();

    function notify() {
        listeners.forEach(function (fn) {
            try { fn(); } catch (e) { /* one broken subscriber must not stop updates */ }
        });
    }

    return {
        getState: function () { return state; },
        setState: function (next) {
            state = next && typeof next === 'object' ? next : null;
            notify();
        },
        clear: function () {
            state = null;
            notify();
        },
        subscribe: function (fn) {
            listeners.add(fn);
            return function () { listeners.delete(fn); };
        },
    };
}
