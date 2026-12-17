// ui-state.js — R909 follow-up: общее хранилище UI-состояния для legacy-
// страниц (вкладки, фильтры, черновики), независимое от серверных данных.
//
// ЗАЧЕМ. Правило R909: выбор вкладки, фильтр и раскрытые строки — это UI-
// состояние, а не данные сервера. Современный остров хранит его в
// src/modern/stores/ui-state-store.js (ключи с префиксом ollamalegion.ui.v1.).
// Legacy-модули (app.js/app-listeners.js) не входят в бандл, поэтому получают
// тот же ключ и тот же sessionStorage через window.UIState. Автообновление и F5
// возвращают оператору выбранную вкладку «Прокси», поиск и уровень логов.
//
// При недоступном sessionStorage (приватный режим, sandbox) остаётся in-memory
// fallback в пределах жизни страницы; повреждённый JSON не ломает страницу.
(function (root) {
    'use strict';

    var PREFIX = 'ollamalegion.ui.v1.';
    var memory = Object.create(null);

    function fullKey(key) {
        return PREFIX + String(key == null ? '' : key);
    }

    function storage() {
        try {
            if (typeof sessionStorage !== 'undefined' && sessionStorage) return sessionStorage;
        } catch (e) { /* приватный режим или sandbox */ }
        return null;
    }

    function readRaw(key) {
        var k = fullKey(key);
        try {
            var s = storage();
            if (s) {
                var value = s.getItem(k);
                if (value !== null && value !== undefined) return String(value);
            }
        } catch (e) { /* читаем из памяти */ }
        return Object.prototype.hasOwnProperty.call(memory, k) ? memory[k] : null;
    }

    function writeRaw(key, value) {
        var k = fullKey(key);
        var text = String(value == null ? '' : value);
        memory[k] = text;
        try {
            var s = storage();
            if (s) s.setItem(k, text);
        } catch (e) { /* UI-состояние не критично для работы страницы */ }
    }

    function remove(key) {
        var k = fullKey(key);
        delete memory[k];
        try {
            var s = storage();
            if (s) s.removeItem(k);
        } catch (e) { /* ignore */ }
    }

    function getString(key, fallback) {
        var raw = readRaw(key);
        return raw === null ? fallback : raw;
    }

    function setString(key, value) {
        writeRaw(key, value);
    }

    function getJSON(key, fallback) {
        var raw = readRaw(key);
        if (raw === null || raw === '') return fallback;
        try {
            return JSON.parse(raw);
        } catch (e) {
            return fallback;
        }
    }

    function setJSON(key, value) {
        try {
            writeRaw(key, JSON.stringify(value));
        } catch (e) { /* несериализуемое значение не должно ломать UI */ }
    }

    root.UIState = {
        prefix: PREFIX,
        key: fullKey,
        getString: getString,
        setString: setString,
        getJSON: getJSON,
        setJSON: setJSON,
        remove: remove
    };
})(typeof window !== 'undefined' ? window : globalThis);

