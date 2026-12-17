/**
 * R909 logs store — внешний источник данных для Preact-острова системных логов.
 *
 * Логи приходят не REST-опросом, а WebSocket-потоком (и localStorage-очередью
 * legacy-слоя). Legacy renderLogs() теперь не пересоздаёт #logsContainer, а
 * кладёт массив в этот store; подписанный Preact-компонент сам обновляет
 * keyed-строки. Это сохраняет раскрытые сообщения, открытые поля и позицию
 * прокрутки при каждом новом логе/смене фильтра.
 */
export function createLogsStore() {
    let entries = [];
    const listeners = new Set();

    return {
        getEntries() {
            return entries;
        },
        setEntries(next) {
            // Копия важна: legacy-код может передать тот же массив после смены
            // window.logFilters. Новый reference гарантирует перерисовку даже
            // тогда, когда сами объекты логов не менялись.
            entries = Array.isArray(next) ? next.slice() : [];
            listeners.forEach(function (listener) {
                try { listener(); } catch (e) { /* один подписчик не должен ломать поток */ }
            });
        },
        subscribe(listener) {
            listeners.add(listener);
            return function () { listeners.delete(listener); };
        },
    };
}
