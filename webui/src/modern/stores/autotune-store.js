// autotune-store.js — R909 stage 3: снимок списка моделей AutoTune для
// keyed Preact-острова. AutoTuneSettings остаётся владельцем данных и API.
export function createAutotuneStore() {
    let snapshot = {
        models: [],
        config: { globalEnabled: true, perModel: {} },
        resetVersion: 0,
    };
    const listeners = new Set();

    function emit() {
        listeners.forEach(function (fn) {
            try { fn(); } catch (e) { /* подписчик не должен ломать рендер */ }
        });
    }

    return {
        getSnapshot() {
            return snapshot;
        },
        setSnapshot(models, config) {
            snapshot = {
                models: Array.isArray(models) ? models.slice() : [],
                config: config && typeof config === 'object'
                    ? {
                        globalEnabled: config.globalEnabled !== false,
                        perModel: (config.perModel && typeof config.perModel === 'object') ? config.perModel : {},
                    }
                    : { globalEnabled: true, perModel: {} },
                resetVersion: snapshot.resetVersion,
            };
            emit();
        },
        resetDrafts() {
            snapshot = {
                models: snapshot.models,
                config: snapshot.config,
                resetVersion: snapshot.resetVersion + 1,
            };
            emit();
        },
        subscribe(fn) {
            listeners.add(fn);
            return function () { listeners.delete(fn); };
        },
    };
}
