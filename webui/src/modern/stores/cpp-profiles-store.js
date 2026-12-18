// cpp-profiles-store.js — R909 stage 3: снимок списка per-model профилей для
// keyed Preact-острова. CppWorkerParams остаётся владельцем данных и действий.
export function createCppProfilesStore() {
    let models = {};
    const listeners = new Set();

    function emit() {
        listeners.forEach(function (fn) {
            try { fn(); } catch (e) { /* подписчик не должен ломать рендер */ }
        });
    }

    return {
        getModels() {
            return models;
        },
        setModels(next) {
            models = (next && typeof next === 'object' && !Array.isArray(next)) ? next : {};
            emit();
        },
        subscribe(fn) {
            listeners.add(fn);
            return function () { listeners.delete(fn); };
        },
    };
}
