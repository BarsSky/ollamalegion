/**
 * R909 backends store — снимок списка бэкендов для Preact-таблицы.
 *
 * legacy backendsPage() по-прежнему получает уже отфильтрованный и
 * отсортированный список (как и раньше) и передаёт его сюда. Остров не знает
 * про фильтры/API и не создаёт второй источник данных: он только keyed-рендерит
 * строки и хранит UI-состояние раскрытых ID.
 */
export function createBackendsStore() {
    let backends = [];
    const listeners = new Set();

    return {
        getBackends() {
            return backends;
        },
        setBackends(next) {
            backends = Array.isArray(next) ? next.slice() : [];
            listeners.forEach(function (listener) {
                try { listener(); } catch (e) { /* подписчик не должен ломать поток */ }
            });
        },
        subscribe(listener) {
            listeners.add(listener);
            return function () { listeners.delete(listener); };
        },
    };
}
