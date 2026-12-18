// gguf-backends-store.js — R909 stage 3: снимок левого списка GGUF для
// keyed Preact-острова. Legacy-код остаётся источником данных; стор только
// сообщает компоненту, что список/состояние изменилось.
export function createGgufBackendsStore() {
    let backends = [];
    const listeners = new Set();

    return {
        getBackends() {
            return backends;
        },
        setBackends(next) {
            backends = Array.isArray(next) ? next.slice() : [];
            listeners.forEach(function (fn) {
                try { fn(); } catch (e) { /* подписчик не должен ломать обновление */ }
            });
        },
        subscribe(fn) {
            listeners.add(fn);
            return function () { listeners.delete(fn); };
        },
    };
}
