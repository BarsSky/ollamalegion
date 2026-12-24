#!/usr/bin/env node
/*
 * monitor-session-grouping.test.js
 *
 * Monitor Sessions: сессии одного клиента (clientName + clientIP) собраны под
 * раскрывающейся плашкой-группой, дочерние строки сохраняют прежние 7 колонок.
 *
 * ЧТО ПРОВЕРЯЕТСЯ:
 *   1. Ключ группы: encodeURIComponent(clientName) + encodeURIComponent(clientIP);
 *      если оба поля пусты — у каждой сессии своя группа.
 *   2. Группировка и детерминированная сортировка (свежая активность сверху,
 *      затем имя/IP), порядок дочерних строк стабилен.
 *   3. Разметка: parent row = <td colspan="7"> с <button type="button">,
 *      aria-expanded, caret, иконка/имя, IP, счётчик сессий; у дочерних строк
 *      по-прежнему 7 ячеек. sessionCount считает сессии, а не группы.
 *   4. Экранирование clientName/clientIP через MA.esc.
 *   5. Поля могут отсутствовать (нет clientName, clientIP, id, chatId, backendId,
 *      lastRequestAt) — рендер не падает и не печатает undefined/NaN.
 *   6. chatId имеет приоритет над id в подписи дочерней строки.
 *   7. Клик по кнопке переключает aria-expanded и скрывает/показывает дочерние
 *      строки; состояние переживает повторный updateUI (опрос) и новую загрузку
 *      страницы (sessionStorage).
 *   8. Пустое состояние остаётся <td colspan="7">.
 *   9. CSS для плашки/каретки/отступа и i18n-ключ в en.js и ru.js.
 *
 * ЗАПУСК: node webui/tests/monitor-session-grouping.test.js
 */
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const REPO_ROOT = path.resolve(__dirname, '..', '..');
const WEBUI = process.env.WEBUI_ROOT
  ? path.resolve(process.env.WEBUI_ROOT)
  : path.join(REPO_ROOT, 'webui');

const STATE = path.join(WEBUI, 'js', 'monitor', 'state.js');
const PANELS = path.join(WEBUI, 'js', 'monitor', 'ui-renderer-panels.js');
const RENDERER = path.join(WEBUI, 'js', 'monitor', 'ui-renderer.js');
const MONITOR_CSS = path.join(WEBUI, 'css', 'monitor-app.css');
const EN = path.join(WEBUI, 'js', 'i18n', 'en.js');
const RU = path.join(WEBUI, 'js', 'i18n', 'ru.js');

let failures = 0;
let passed = 0;
function check(name, fn) {
  try {
    const detail = fn();
    passed++;
    console.log('  PASS  ' + name + (detail ? ' — ' + detail : ''));
  } catch (e) {
    failures++;
    console.log('  FAIL  ' + name + ' — ' + (e && e.message));
  }
}

const I18N_MAP = {
  'monitor.common.noData': 'No data',
  'monitor.table.sessionsCount': 'Sessions',
  'monitor.sessions.toggle': "Show or hide this client's sessions",
  'monitor.sessions.owner': 'owner',
  'monitor.sessions.ownerTitle': 'This chat owns the loaded model copy',
  'monitor.sessions.ownerAssign': 'assign',
  'monitor.sessions.ownerAssignTitle': 'Make this chat the owner of the loaded model copy',
  'monitor.sessions.ownerRelease': 'release',
  'monitor.sessions.ownerReleaseTitle': 'Release the owner of the loaded model copy',
  'monitor.sessions.ownerShape': 'shape',
  'monitor.sessions.ownerShapeTitle': "Edit the owner's shape parameters (model reload)",
  'monitor.sessions.slot': 'slot {slot}',
  'monitor.sessions.slotTitle': 'Occupied plan slot'
};

// --- минимальный DOM --------------------------------------------------------
function makeEl(id) {
  const attrs = Object.create(null);
  const handlers = Object.create(null);
  return {
    id: id || '',
    textContent: '',
    innerHTML: '',
    className: '',
    hidden: false,
    value: '',
    checked: false,
    children: [],
    dataset: {},
    style: {},
    parentNode: null,
    setAttribute(k, v) { attrs[k] = String(v); },
    getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
    removeAttribute(k) { delete attrs[k]; },
    addEventListener(ev, fn) { (handlers[ev] = handlers[ev] || []).push(fn); },
    removeEventListener() {},
    appendChild(c) { this.children.push(c); if (c) c.parentNode = this; return c; },
    removeChild(c) { this.children = this.children.filter((x) => x !== c); return c; },
    insertBefore(c) { this.children.unshift(c); if (c) c.parentNode = this; return c; },
    remove() { if (this.parentNode) this.parentNode.removeChild(this); },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    closest() { return null; },
    __handlers: handlers
  };
}

function makeStorage() {
  const data = Object.create(null);
  return {
    getItem(k) { return Object.prototype.hasOwnProperty.call(data, k) ? data[k] : null; },
    setItem(k, v) { data[k] = String(v); },
    removeItem(k) { delete data[k]; },
    clear() { Object.keys(data).forEach((k) => delete data[k]); },
    __data: data
  };
}

function makeSandbox(sharedSessionStorage) {
  const elById = new Map();
  const elBySelector = new Map();
  const consoleErrors = [];
  const getEl = (id) => {
    if (!elById.has(id)) elById.set(id, makeEl(id));
    return elById.get(id);
  };
  const document = {
    getElementById: getEl,
    querySelector(sel) {
      if (!elBySelector.has(sel)) elBySelector.set(sel, makeEl(sel));
      return elBySelector.get(sel);
    },
    querySelectorAll() { return []; },
    createElement(tag) { return makeEl(tag); },
    addEventListener() {},
    removeEventListener() {},
    visibilityState: 'visible',
    body: makeEl('body'),
    documentElement: makeEl('html')
  };
  const sessionStorage = sharedSessionStorage || makeStorage();
  const sandbox = {
    console: {
      log() {}, info() {}, warn() {}, debug() {},
      error(...args) { consoleErrors.push(args.map(String).join(' ')); }
    },
    localStorage: makeStorage(),
    sessionStorage,
    setTimeout, clearTimeout, setInterval, clearInterval,
    Map, Set, URLSearchParams,
    navigator: { language: 'en', languages: ['en'] },
    location: { search: '', origin: 'http://localhost', href: 'http://localhost/monitor.html' },
    document,
    I18N: {
      t(key, vars) {
        let out = Object.prototype.hasOwnProperty.call(I18N_MAP, key) ? I18N_MAP[key] : key;
        if (vars && typeof vars === 'object') {
          Object.keys(vars).forEach(function (name) {
            out = out.replace(new RegExp('\\{' + name + '\\}', 'g'), String(vars[name]));
          });
        }
        return out;
      }
    },
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent() { return true; }
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(fs.readFileSync(STATE, 'utf8'), sandbox, { filename: STATE });
  vm.runInContext(fs.readFileSync(PANELS, 'utf8'), sandbox, { filename: PANELS });
  vm.runInContext(fs.readFileSync(RENDERER, 'utf8'), sandbox, { filename: RENDERER });
  return {
    sandbox,
    document,
    getEl,
    sessionStorage,
    consoleErrors,
    tbody: document.querySelector('#sessionsTable tbody')
  };
}

function makeData(sessions) {
  return {
    cluster: {
      backends: [],
      backendMetrics: [],
      recentClients: [],
      totalRequests: 0,
      rps: 0,
      effectiveBackendType: '',
      queue: { max_size: 100 }
    },
    sessions: { sessions },
    queueDetails: { pending_count: 0, processing_count: 0, all: [] },
    queueStats: {},
    placement: {},
    candidates: null,
    virtualModels: null,
    modelOps: null,
    autoPullConfig: null,
    autoPullStatus: null
  };
}

function iso(secondsAgo) {
  return new Date(Date.now() - secondsAgo * 1000).toISOString();
}

function session(overrides) {
  return Object.assign({
    id: 'session-default',
    clientName: 'client',
    clientIP: '10.0.0.1',
    backendId: 'backend-1',
    model: 'model-1',
    requestCount: 1,
    lastRequestAt: iso(10)
  }, overrides || {});
}

function rowChunks(html) {
  return String(html || '').split('<tr').slice(1).map((chunk) => '<tr' + chunk);
}
function countMatches(text, re) {
  return (String(text).match(re) || []).length;
}
function expandedFor(html, key) {
  // aria-expanded конкретной кнопки плашки (ключ в data-session-group).
  const marker = 'data-session-group="' + key.replace(/&/g, '&amp;').replace(/"/g, '&quot;') + '"';
  const at = String(html).indexOf(marker);
  if (at === -1) return null;
  const tail = String(html).slice(at, at + 400);
  const m = /aria-expanded="(true|false)"/.exec(tail);
  return m ? m[1] : null;
}

// --- 1-2. Группировка и сортировка -----------------------------------------
check('ключ группы кодирует clientName+clientIP и различает пары', () => {
  const { sandbox } = makeSandbox();
  const M = sandbox.MonitorSessions;
  assert.ok(M && typeof M.groupKeyOf === 'function', 'нет MonitorSessions.groupKeyOf');
  const k1 = M.groupKeyOf({ clientName: 'Alice Smith', clientIP: '10.0.0.1' }, 0);
  const k1b = M.groupKeyOf({ clientName: 'Alice Smith', clientIP: '10.0.0.1' }, 3);
  const k2 = M.groupKeyOf({ clientName: 'Alice Smith', clientIP: '10.0.0.2' }, 0);
  const k3 = M.groupKeyOf({ clientName: 'Bob', clientIP: '10.0.0.1' }, 0);
  assert.strictEqual(k1, k1b, 'одинаковые name+IP должны давать один ключ независимо от позиции');
  assert.notStrictEqual(k1, k2, 'разный IP должен давать разные группы');
  assert.notStrictEqual(k1, k3, 'разное имя должно давать разные группы');
  assert.ok(k1.indexOf('Alice%20Smith') !== -1, 'имя должно быть encodeURIComponent: ' + k1);
  assert.ok(k1.indexOf('10.0.0.1') !== -1, 'IP должен быть в ключе: ' + k1);
  return k1;
});

check('если clientName и clientIP пусты — у каждой сессии своя группа', () => {
  const { sandbox } = makeSandbox();
  const M = sandbox.MonitorSessions;
  const sessions = [
    { id: 'anon-1', requestCount: 1 },
    { id: 'anon-2', requestCount: 1 },
    { id: 'anon-1', requestCount: 1 },
    { clientName: 'no-ip', requestCount: 1 },
    { clientIP: '10.1.1.1', requestCount: 1 }
  ];
  const groups = M.groupSessions(sessions);
  assert.strictEqual(groups.length, 5, 'ожидалось 5 групп, получено ' + groups.length);
  const anonGroups = groups.filter((g) => !g.clientName && !g.clientIP);
  assert.strictEqual(anonGroups.length, 3, 'три безымянные сессии должны дать три группы');
  assert.strictEqual(new Set(groups.map((g) => g.key)).size, 5, 'ключи групп должны быть уникальны');
  assert.strictEqual(groups.filter((g) => g.clientName === 'no-ip').length, 1);
  assert.strictEqual(groups.filter((g) => g.clientIP === '10.1.1.1').length, 1);
  return '5 групп, 3 персональные';
});

check('группы сортируются: свежая активность сверху, затем имя и IP', () => {
  const { sandbox } = makeSandbox();
  const M = sandbox.MonitorSessions;
  const sessions = [
    session({ id: 'gamma-1', clientName: 'gamma', clientIP: '10.0.0.1', lastRequestAt: iso(300) }),
    session({ id: 'beta-1', clientName: 'beta', clientIP: '10.0.0.2', lastRequestAt: iso(100) }),
    session({ id: 'alpha-2', clientName: 'alpha', clientIP: '10.0.0.2', lastRequestAt: iso(50) }),
    session({ id: 'alpha-1', clientName: 'alpha', clientIP: '10.0.0.1', lastRequestAt: iso(50) })
  ];
  const order = Array.from(M.groupSessions(sessions), (g) => g.clientName + '/' + g.clientIP);
  assert.deepStrictEqual(order, [
    'alpha/10.0.0.1', 'alpha/10.0.0.2', 'beta/10.0.0.2', 'gamma/10.0.0.1'
  ], 'порядок групп: ' + order.join(' | '));
  // Детерминированность: повторный вызов даёт тот же порядок.
  const again = Array.from(M.groupSessions(sessions), (g) => g.key);
  assert.deepStrictEqual(again, Array.from(M.groupSessions(sessions), (g) => g.key));
  return order.join(' > ');
});

check('дочерние сессии сохраняют исходный порядок внутри группы', () => {
  const { sandbox } = makeSandbox();
  const M = sandbox.MonitorSessions;
  const sessions = [
    session({ id: 'first', clientName: 'alice', clientIP: '10.0.0.1', lastRequestAt: iso(500) }),
    session({ id: 'second', clientName: 'alice', clientIP: '10.0.0.1', lastRequestAt: iso(5) }),
    session({ id: 'other', clientName: 'bob', clientIP: '10.0.0.2', lastRequestAt: iso(100) }),
    session({ id: 'third', clientName: 'alice', clientIP: '10.0.0.1', lastRequestAt: iso(100) })
  ];
  const groups = M.groupSessions(sessions);
  const alice = groups.find((g) => g.clientName === 'alice');
  assert.ok(alice, 'нет группы alice');
  assert.deepStrictEqual(Array.from(alice.sessions, (s) => s.id), ['first', 'second', 'third']);
  assert.strictEqual(groups[0].clientName, 'alice', 'группа с самой свежей активностью должна быть первой');
  return 'alice: first, second, third';
});

// --- 3. Рендер плашки и дочерних строк -------------------------------------
check('рендер: плашка colspan=7 с кнопкой/aria-expanded/caret/иконкой/IP/счётчиком', () => {
  const { sandbox, tbody, getEl } = makeSandbox();
  const sessions = [
    session({ id: 'a-1', clientName: 'alice', clientIP: '10.0.0.1', lastRequestAt: iso(5) }),
    session({ id: 'a-2', clientName: 'alice', clientIP: '10.0.0.1', lastRequestAt: iso(20) }),
    session({ id: 'b-1', clientName: 'bob', clientIP: '10.0.0.2', lastRequestAt: iso(100) })
  ];
  sandbox.updateUI(makeData(sessions));
  const html = tbody.innerHTML;
  const rows = rowChunks(html);
  const groupRows = rows.filter((r) => /^<tr class="session-group-row"/.test(r));
  const childRows = rows.filter((r) => /^<tr class="session-child-row"/.test(r));
  assert.strictEqual(groupRows.length, 2, 'плашек групп: ' + groupRows.length);
  assert.strictEqual(childRows.length, 3, 'дочерних строк: ' + childRows.length);
  assert.ok(/^<tr class="session-group-row"[^>]*><td colspan="7"><button type="button"/.test(groupRows[0]),
    'parent row должен быть <td colspan="7"> с настоящей <button type="button">');
  assert.strictEqual(countMatches(groupRows[0], /aria-expanded="true"/g), 1, 'у кнопки нет aria-expanded="true"');
  assert.ok(/class="session-group-caret"/.test(groupRows[0]), 'нет caret');
  assert.ok(/class="session-group-icon"/.test(groupRows[0]), 'нет иконки клиента');
  assert.ok(/class="session-group-name"/.test(groupRows[0]) && groupRows[0].indexOf('alice') !== -1, 'нет имени клиента');
  assert.ok(/class="session-group-ip"/.test(groupRows[0]) && groupRows[0].indexOf('10.0.0.1') !== -1, 'нет IP клиента');
  assert.ok(groupRows[0].indexOf('Sessions: 2') !== -1, 'нет счётчика дочерних сессий: ' + groupRows[0]);
  for (const child of childRows) {
    assert.strictEqual(countMatches(child, /<td[ >]/g), 7, 'у дочерней строки должно остаться 7 ячеек');
  }
  // sessionCount — число сессий (3), а не групп (2).
  assert.strictEqual(String(getEl('sessionCount').textContent), '3',
    'sessionCount должен быть числом сессий: ' + getEl('sessionCount').textContent);
  return '2 плашки, 3 дочерние строки, sessionCount=3';
});

check('подпись дочерней строки: chatId приоритетнее id, иначе короткий id', () => {
  const { sandbox, tbody } = makeSandbox();
  const sessions = [
    session({ id: 'session-1234567890abcdef', chatId: 'chat-xyz-987', clientName: 'alice', clientIP: '10.0.0.1' }),
    session({ id: 'session-abcdef1234567890', clientName: 'bob', clientIP: '10.0.0.2' })
  ];
  sandbox.updateUI(makeData(sessions));
  const html = tbody.innerHTML;
  assert.ok(html.indexOf('chat-xyz-987…') !== -1, 'chatId не использован как подпись: ' + html);
  assert.ok(html.indexOf('session-1234567…') === -1, 'при наличии chatId старый id не должен показываться');
  assert.ok(html.indexOf('session-abcdef12…') !== -1, 'без chatId должен показываться короткий id');
  return 'chatId… и session-abcdef12…';
});

check('владелец копии: бейдж только у чата-владельца, гостю на той же копии не показывается', () => {
  const { sandbox, tbody } = makeSandbox();
  const sessions = [
    session({ id: 'owner-session', clientName: 'alice', clientIP: '10.0.0.1',
      chatId: 'chat-owner-1', chatKey: 'chat:owner', isModelOwner: true,
      modelOwnerChatId: 'chat-owner-1', modelOwnerChatKey: 'chat:owner' }),
    session({ id: 'guest-session', clientName: 'alice', clientIP: '10.0.0.1',
      chatId: 'chat-guest-1', chatKey: 'chat:guest', isModelOwner: false,
      modelOwnerChatId: 'chat-owner-1', modelOwnerChatKey: 'chat:owner' })
  ];
  sandbox.updateUI(makeData(sessions));
  const html = tbody.innerHTML;
  const rows = rowChunks(html).filter((r) => /^<tr class="session-child-row"/.test(r));
  const ownerRow = rows.find((r) => r.indexOf('chat-owner-1') !== -1);
  const guestRow = rows.find((r) => r.indexOf('chat-guest-1') !== -1);
  assert.ok(ownerRow, 'строка чата-владельца не найдена');
  assert.ok(guestRow, 'строка гостевого чата не найдена');
  assert.ok(/session-owner-badge/.test(ownerRow), 'у владельца нет бейджа');
  assert.ok(ownerRow.indexOf('chat-owner-1') !== -1, 'в строке нет chatId владельца');
  assert.strictEqual(countMatches(html, /session-owner-badge/g), 1,
    'бейдж owner должен быть ровно у одного чата: ' + html);
  assert.ok(!/session-owner-badge/.test(guestRow), 'гостю на той же копии показан owner-бейдж');
  // R910: кнопки ручного управления владельцем.
  assert.ok(/data-owner-action="release"/.test(ownerRow), 'у владельца нет кнопки release');
  assert.ok(/data-owner-action="shape"/.test(ownerRow), 'у владельца нет кнопки shape');
  assert.ok(/data-owner-action="assign"/.test(guestRow), 'гостю нет кнопки assign');
  assert.ok(!/data-owner-action="assign"/.test(ownerRow), 'владельцу показана кнопка assign');
  assert.ok(!/data-owner-action="shape"/.test(guestRow), 'гостю показана кнопка shape');
  assert.ok(ownerRow.indexOf('data-owner-backend="backend-1"') !== -1, 'в release нет backendId');
  assert.ok(guestRow.indexOf('data-owner-model="model-1"') !== -1, 'в assign нет model');
  assert.ok(guestRow.indexOf('data-owner-chat-key="chat:guest"') !== -1, 'в assign нет chatKey');
  return 'owner-бейдж и кнопки assign/release только у своих чатов';
});

check('клик по owner-action вызывает ownerControlAction с параметрами строки', () => {
  const { sandbox, tbody } = makeSandbox();
  sandbox.updateUI(makeData([
    session({ id: 'owner-session', clientName: 'alice', clientIP: '10.0.0.1',
      chatId: 'chat-owner-1', chatKey: 'chat:owner', isModelOwner: true })
  ]));
  let called = null;
  sandbox.ownerControlAction = function() { called = Array.prototype.slice.call(arguments); };
  const clickHandlers = tbody.__handlers.click || [];
  assert.ok(clickHandlers.length > 0, 'на tbody не повешен обработчик клика');
  const attrs = {
    'data-owner-action': 'release',
    'data-owner-backend': 'backend-1',
    'data-owner-model': 'model-1',
    'data-owner-chat-key': 'chat:owner',
    'data-owner-chat-id': 'chat-owner-1'
  };
  const fakeButton = {
    parentNode: tbody,
    getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; }
  };
  clickHandlers[0]({ target: fakeButton });
  assert.deepStrictEqual(called,
    ['release', 'backend-1', 'model-1', 'chat:owner', 'chat-owner-1'],
    'owner-control click передал неверные аргументы: ' + JSON.stringify(called));

  // shape-кнопка идёт по тому же делегированному обработчику.
  attrs['data-owner-action'] = 'shape';
  clickHandlers[0]({ target: fakeButton });
  assert.deepStrictEqual(called,
    ['shape', 'backend-1', 'model-1', 'chat:owner', 'chat-owner-1'],
    'shape click передал неверные аргументы: ' + JSON.stringify(called));
  return 'release/shape + backend/model/chatKey/chatId';
});

// --- 4. Экранирование -------------------------------------------------------
check('clientName/clientIP экранируются через MA.esc (XSS закрыт)', () => {
  const { sandbox, tbody } = makeSandbox();
  const evilName = '<img src=x onerror="alert(1)">';
  const evilIP = '10.0.0.1"><script>alert(2)</script>';
  sandbox.updateUI(makeData([session({ id: 'evil', clientName: evilName, clientIP: evilIP })]));
  const html = tbody.innerHTML;
  assert.strictEqual(html.indexOf('<img'), -1, 'сырой <img> из clientName попал в HTML');
  assert.strictEqual(html.indexOf('<script'), -1, 'сырой <script> из clientIP попал в HTML');
  assert.ok(html.indexOf('&lt;img') !== -1, 'экранированный clientName не найден');
  assert.ok(html.indexOf('&lt;script') !== -1, 'экранированный clientIP не найден');
  assert.strictEqual(html.indexOf(evilName), -1, 'исходное имя клиента осталось в HTML без экранирования');
  assert.strictEqual(html.indexOf(evilIP), -1, 'исходный IP остался в HTML без экранирования');
  // В атрибуте data-session-group не должно быть сырых кавычек.
  const attr = /data-session-group="([^"]*)"/.exec(html);
  assert.ok(attr, 'нет data-session-group');
  assert.ok(attr[1].indexOf('"') === -1, 'кавычка в атрибуте группы не экранирована');
  return 'имя и IP экранированы';
});

// --- 5. Отсутствующие поля --------------------------------------------------
check('отсутствующие поля не ломают рендер и не печатают undefined/NaN', () => {
  const { sandbox, tbody, consoleErrors } = makeSandbox();
  const sessions = [
    { id: 'anon-1', requestCount: 2, model: 'm', lastRequestAt: iso(5) },
    { id: 'anon-2', requestCount: 2, model: 'm', lastRequestAt: iso(6) },
    { id: 'name-only', clientName: 'name-only', requestCount: 2, model: 'm', lastRequestAt: iso(7) },
    { id: 'ip-only', clientIP: '10.9.9.9', requestCount: 2, model: 'm', lastRequestAt: iso(8) },
    { requestCount: 2, model: 'm' },
    { id: 'full', clientName: 'full', clientIP: '10.8.8.8', requestCount: 2, model: 'm', lastRequestAt: iso(9) }
  ];
  sandbox.updateUI(makeData(sessions));
  const html = tbody.innerHTML;
  const groupRows = rowChunks(html).filter((r) => /^<tr class="session-group-row"/.test(r));
  const childRows = rowChunks(html).filter((r) => /^<tr class="session-child-row"/.test(r));
  assert.strictEqual(groupRows.length, 6, 'должно быть 6 групп (каждая безымянная — своя), получено ' + groupRows.length);
  assert.strictEqual(childRows.length, 6, 'должно быть 6 дочерних строк, получено ' + childRows.length);
  assert.strictEqual(html.indexOf('undefined'), -1, 'в HTML попало undefined');
  assert.strictEqual(html.indexOf('NaN'), -1, 'в HTML попало NaN');
  assert.strictEqual(html.indexOf('null'), -1, 'в HTML попало null');
  assert.ok(consoleErrors.every((m) => m.indexOf('render sessions failed') === -1),
    'renderSessions бросил исключение: ' + consoleErrors.join(' | '));
  assert.ok(html.indexOf('>-</td>') !== -1, 'у сессии без id подпись должна быть "-"');
  return '6 групп, 6 строк, без undefined/NaN';
});

// --- 7. Раскрытие/сворачивание + sessionStorage -----------------------------
check('клик переключает группу; состояние переживает опрос и новую загрузку', () => {
  const sharedStore = makeStorage();
  const first = makeSandbox(sharedStore);
  const sessions = [
    session({ id: 'alice-1', clientName: 'alice', clientIP: '10.0.0.1', lastRequestAt: iso(5) }),
    session({ id: 'alice-2', clientName: 'alice', clientIP: '10.0.0.1', lastRequestAt: iso(10) }),
    session({ id: 'bob-1', clientName: 'bob', clientIP: '10.0.0.2', lastRequestAt: iso(100) })
  ];
  first.sandbox.updateUI(makeData(sessions));
  const aliceKey = first.sandbox.MonitorSessions.groupSessions(sessions)
    .find((g) => g.clientName === 'alice').key;
  let html = first.tbody.innerHTML;
  assert.strictEqual(expandedFor(html, aliceKey), 'true', 'alice изначально должна быть раскрыта');
  assert.ok(html.indexOf('alice-1…') !== -1 && html.indexOf('alice-2…') !== -1);

  // Имитируем настоящий клик по кнопке плашки (делегированный обработчик на tbody).
  const clickHandlers = first.tbody.__handlers.click || [];
  assert.ok(clickHandlers.length > 0, 'на tbody не повешен обработчик клика');
  const fakeButton = {
    parentNode: first.tbody,
    getAttribute(k) { return k === 'data-session-group' ? aliceKey : null; }
  };
  clickHandlers[0]({ target: fakeButton });

  html = first.tbody.innerHTML;
  assert.strictEqual(expandedFor(html, aliceKey), 'false', 'после клика aria-expanded должен стать false');
  assert.strictEqual(html.indexOf('alice-1…'), -1, 'дочерние строки alice должны скрыться');
  assert.ok(html.indexOf('bob-1…') !== -1, 'дочерние строки другой группы должны остаться');
  const stored = JSON.parse(sharedStore.getItem(first.sandbox.MonitorSessions.storageKey) || '[]');
  assert.deepStrictEqual(stored, [aliceKey], 'ключ свёрнутой группы не записан в sessionStorage');

  // Опрос: updateUI приходит с теми же данными — состояние не должно сброситься.
  first.sandbox.updateUI(makeData(sessions));
  html = first.tbody.innerHTML;
  assert.strictEqual(expandedFor(html, aliceKey), 'false', 'опрос сбросил свёрнутое состояние');
  assert.strictEqual(html.indexOf('alice-1…'), -1);

  // Новая загрузка страницы с тем же sessionStorage — состояние сохраняется.
  const second = makeSandbox(sharedStore);
  second.sandbox.updateUI(makeData(sessions));
  html = second.tbody.innerHTML;
  assert.strictEqual(expandedFor(html, aliceKey), 'false', 'новая загрузка потеряла состояние из sessionStorage');
  assert.strictEqual(html.indexOf('alice-1…'), -1);

  // Повторный клик (через публичный helper) раскрывает обратно.
  second.sandbox.MonitorSessions.toggle(aliceKey);
  html = second.tbody.innerHTML;
  assert.strictEqual(expandedFor(html, aliceKey), 'true', 'повторный toggle не раскрыл группу');
  assert.ok(html.indexOf('alice-1…') !== -1 && html.indexOf('alice-2…') !== -1, 'дочерние строки не вернулись');
  assert.deepStrictEqual(JSON.parse(sharedStore.getItem(second.sandbox.MonitorSessions.storageKey) || '[]'), []);
  return 'click -> collapse -> poll -> reload -> toggle';
});

// --- 8. Пустое состояние ----------------------------------------------------
check('пустое состояние сохраняет colspan=7', () => {
  const { sandbox, tbody, getEl } = makeSandbox();
  sandbox.updateUI(makeData([]));
  const html = tbody.innerHTML;
  assert.ok(html.indexOf('<td colspan="7"') !== -1, 'нет пустой строки colspan=7: ' + html);
  assert.ok(html.indexOf('No data') !== -1, 'нет текста пустого состояния');
  assert.strictEqual(String(getEl('sessionCount').textContent), '0');
  return html;
});

// --- 8b. R1113: сессия → слот плана ---------------------------------------
check('R1113: активная сессия показывает занятый слот и его request/session', () => {
  const { sandbox, tbody } = makeSandbox();
  sandbox.updateUI(makeData([session({
    id: 'slot-session',
    slots: [{ slot: 0, class: 'agent1', ctx: 131072, requestId: 'req-abc', sessionId: 'slot-session' }]
  })]));
  const html = tbody.innerHTML;
  assert.ok(html.indexOf('agent1#0') !== -1, 'нет бейджа agent1#0: ' + html);
  assert.ok(html.indexOf('session-slot-badge') !== -1, 'нет бейджа слота');
  assert.ok(html.indexOf('req-abc') !== -1, 'requestId не попал в title/строку');
  assert.ok(html.indexOf('slot agent1#0') !== -1, 'i18n-подпись слота не отрисована');
  return 'agent1#0 + requestId в строке сессии';
});

// --- 9. CSS и i18n ----------------------------------------------------------
check('CSS: плашка, каретка и отступ дочерних строк добавлены', () => {
  const css = fs.readFileSync(MONITOR_CSS, 'utf8');
  assert.ok(/\.session-group-toggle\s*\{/.test(css), 'нет правила .session-group-toggle');
  assert.ok(/\.session-group-caret\s*\{/.test(css), 'нет правила .session-group-caret');
  assert.ok(/\.session-group-toggle\[aria-expanded="true"\]\s+\.session-group-caret/.test(css),
    'каретка не реагирует на aria-expanded');
  assert.ok(/\.session-child-row\s+td:first-child\s*\{[^}]*padding-left\s*:/.test(css),
    'нет отступа дочерних строк');
  return '.session-group-toggle / .session-group-caret / .session-child-row indent';
});

check('i18n: ключ переключателя есть в en.js и ru.js и используется в рендере', () => {
  const en = fs.readFileSync(EN, 'utf8');
  const ru = fs.readFileSync(RU, 'utf8');
  const renderer = fs.readFileSync(RENDERER, 'utf8');
  assert.ok(/"monitor\.sessions\.toggle"\s*:/.test(en), 'нет monitor.sessions.toggle в en.js');
  assert.ok(/"monitor\.sessions\.toggle"\s*:/.test(ru), 'нет monitor.sessions.toggle в ru.js');
  assert.ok(renderer.indexOf("'monitor.sessions.toggle'") !== -1,
    'monitor.sessions.toggle добавлен в словари, но не используется в ui-renderer.js');
  assert.ok(renderer.indexOf("'monitor.table.sessionsCount'") !== -1,
    'счётчик дочерних сессий должен переиспользовать monitor.table.sessionsCount');
  ['monitor.sessions.owner', 'monitor.sessions.ownerTitle',
    'monitor.sessions.ownerAssign', 'monitor.sessions.ownerAssignTitle',
    'monitor.sessions.ownerRelease', 'monitor.sessions.ownerReleaseTitle',
    'monitor.sessions.ownerShape', 'monitor.sessions.ownerShapeTitle'].forEach(function(key) {
    assert.ok(new RegExp('"' + key.replace(/\./g, '\\.') + '"\\s*:').test(en), 'нет ' + key + ' в en.js');
    assert.ok(new RegExp('"' + key.replace(/\./g, '\\.') + '"\\s*:').test(ru), 'нет ' + key + ' в ru.js');
    assert.ok(renderer.indexOf("'" + key + "'") !== -1, key + ' не используется в ui-renderer.js');
  });
  return 'en/ru parity, ключи используются';
});

console.log('');
if (failures > 0) {
  console.log('ИТОГ: провалено проверок — ' + failures + ', пройдено — ' + passed);
  process.exit(1);
}
console.log('ИТОГ: все проверки пройдены (' + passed + ')');
