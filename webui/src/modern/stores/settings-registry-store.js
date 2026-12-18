// settings-registry-store.js — R909 stage 3: ревизия снимка горячих настроек
// для keyed Preact-острова. Данные остаются в legacy SettingsRegistry; стор
// только сообщает, что state изменился и строки пора перечитать.
export function createSettingsRegistryStore() {
    let revision = 0;
    const listeners = new Set();

    return {
        getRevision() {
            return revision;
        },
        refresh() {
            revision++;
            listeners.forEach(function (fn) {
                try { fn(); } catch (e) { /* подписчик не должен ломать рендер */ }
            });
        },
        subscribe(fn) {
            listeners.add(fn);
            return function () { listeners.delete(fn); };
        },
    };
}
