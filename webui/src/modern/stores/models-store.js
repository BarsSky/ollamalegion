/**
 * R909 models store — снимок карточек моделей для Preact-сетки.
 *
 * Legacy modelsPage() по-прежнему собирает allModels/dedupedModels/backendMap
 * (фильтр бэкендов и история загрузки остаются там) и передаёт готовый снимок.
 * Store хранит данные одной ссылкой; выбор, сортировка и поиск остаются UI-
 * состоянием (bulkModels + legacy DOM-хелперы), а не частью серверного снимка.
 */
export function createModelsStore() {
    let payload = { models: [], backendMap: {} };
    const listeners = new Set();

    return {
        getModels() {
            return payload;
        },
        setModels(next) {
            if (next && typeof next === 'object') {
                payload = {
                    models: Array.isArray(next.models) ? next.models.slice() : [],
                    backendMap: next.backendMap && typeof next.backendMap === 'object' ? next.backendMap : {},
                };
            } else {
                payload = { models: [], backendMap: {} };
            }
            listeners.forEach(function (listener) {
                try { listener(); } catch (e) { /* поток не должен ломаться из-за одного подписчика */ }
            });
        },
        subscribe(listener) {
            listeners.add(listener);
            return function () { listeners.delete(listener); };
        },
    };
}
