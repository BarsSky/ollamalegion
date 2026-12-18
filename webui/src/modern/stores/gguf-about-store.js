// GGUF About pane store — R909 follow-up.
//
// The legacy GGUF renderer supplies the already-built chrome (header/tabs HTML)
// and keyed About sections; Preact keeps the section DOM nodes stable while
// auto-refresh updates the data. The store is intentionally tiny and has no
// network logic: GgufModule remains the owner of server state.
export function createGgufAboutStore() {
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
