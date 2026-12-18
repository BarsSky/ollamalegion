// backend-limits-store.js — R909 stage 3: снимок списка бэкендов для keyed
// таблицы лимитов. AppModels остаётся владельцем данных и сохранения.
export function createBackendLimitsStore() {
    let backends = [];
    let resetVersion = 0;
    const listeners = new Set();

    function emit() {
        listeners.forEach(function (fn) {
            try { fn(); } catch (e) { /* подписчик не должен ломать рендер */ }
        });
    }

    return {
        getBackends() {
            return backends;
        },
        getSnapshot() {
            return { backends: backends, resetVersion: resetVersion };
        },
        setBackends(next) {
            backends = Array.isArray(next) ? next.slice() : [];
            emit();
        },
        resetDrafts() {
            resetVersion++;
            emit();
        },
        subscribe(fn) {
            listeners.add(fn);
            return function () { listeners.delete(fn); };
        },
    };
}
