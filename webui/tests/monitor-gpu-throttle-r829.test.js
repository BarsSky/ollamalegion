#!/usr/bin/env node
/*
 * monitor-gpu-throttle-r829.test.js — R829 (2026-12-03)
 *
 * ЗАЧЕМ. Живая жалоба оператора: «в мониторе в WebUI выскакивает предупреждение
 * по троттлингу в видеокарте при 52 градусах — это верная информация или
 * температура подаётся неверно? Потому что 52 градуса это ещё нормальная
 * температура работы видеокарты».
 *
 * ЧТО БЫЛО. Температура подавалась ВЕРНО (51-52 °C совпадает с nvidia-smi), но
 * панель считала тревогой ЛЮБУЮ непустую маску причин NVML. Живой снимок стенда:
 *
 *   "temperature": 51, "powerUsage": 21, "powerLimit": 220, "gpuClock": 210,
 *   "throttleReasons": 1, "throttleReasonsList": ["gpu_idle"], "throttleKnown": true
 *
 * Бит 0 (`gpu_idle`) — это «карта в простое, частоты снижены штатно» (P8, 210
 * MHz, 21 W), а не ограничение производительности. Панель же рисовала красный
 * баннер «карта сообщает троттлинг (gpu_idle) при 51 °C» и 🔥 рядом с
 * температурой. Балансер при этом трактовал маску ПРАВИЛЬНО
 * (internal/balancer/bottleneck_classifier.go::hasThrottleR495 исключает биты 1 и
 * 2) — расходились панель и балансер, а не датчик.
 *
 * ЧТО ПРОВЕРЯЕТ:
 *   1. `gpu_idle` (и прочие благоприятные причины) — не тревога;
 *   2. настоящие причины (hw_thermal_slowdown, hw_slowdown, sw_power_cap,
 *      hw_power_brake_slowdown) — тревога;
 *   3. неизвестная причина не проглатывается (fail-open);
 *   4. баннер в ui-renderer.js строится по split.active, а не по длине списка;
 *   5. 🔥 у температуры — только за активный троттлинг;
 *   6. ключ подсказки есть и в ru, и в en.
 *
 * НЕ-ВАКУУМНОСТЬ: git show HEAD:webui/js/monitor/ui-renderer.js >
 * /tmp/old-renderer.js && UI_RENDERER_TARGET=/tmp/old-renderer.js node
 * webui/tests/monitor-gpu-throttle-r829.test.js → КРАСНЕЕТ (в старом файле нет ни
 * splitGpuThrottleReasonsR829, ни условия по active).
 *
 * ЗАПУСК: node webui/tests/monitor-gpu-throttle-r829.test.js
 */
'use strict';

const fs = require('fs');
const path = require('path');
const vm = require('vm');

const REPO_ROOT = path.resolve(__dirname, '..', '..');
const PANELS = path.join(REPO_ROOT, 'webui', 'js', 'monitor', 'ui-renderer-panels.js');
const RENDERER = process.env.UI_RENDERER_TARGET
  ? path.resolve(process.env.UI_RENDERER_TARGET)
  : path.join(REPO_ROOT, 'webui', 'js', 'monitor', 'ui-renderer.js');
const RU = path.join(REPO_ROOT, 'webui', 'js', 'i18n', 'ru.js');
const EN = path.join(REPO_ROOT, 'webui', 'js', 'i18n', 'en.js');

let failures = 0;
function check(name, ok, detail) {
  if (ok) {
    console.log('  \u2713 ' + name);
  } else {
    failures++;
    console.log('  \u2717 ' + name + (detail ? ' — ' + detail : ''));
  }
}

// Панель-модуль грузится в минимальном окружении: он берёт window.MonitorApp
// (T/esc) и внутри функций — document. Модуль нужен ради чистых правил
// разбора причин троттлинга.
function loadPanels() {
  const sandbox = {
    console,
    MonitorApp: {
      T: function (k, p) {
        var s = String(k);
        if (p) Object.keys(p).forEach(function (n) { s += ' ' + n + '=' + p[n]; });
        return s;
      },
      esc: function (s) { return String(s == null ? '' : s); },
    },
    document: {
      getElementById() { return null; },
      querySelector() { return null; },
      querySelectorAll() { return []; },
      createElement() { return { style: {}, appendChild() {}, setAttribute() {} }; },
      addEventListener() {},
    },
    localStorage: { getItem() { return null; }, setItem() {}, removeItem() {} },
    location: { search: '' },
    URLSearchParams: function () { this.get = function () { return null; }; },
    setTimeout, clearTimeout,
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(fs.readFileSync(PANELS, 'utf8'), sandbox, { filename: PANELS });
  return sandbox.MonitorUiPanels;
}

console.log('R829: троттлинг GPU — idle не тревога');

const panels = loadPanels();
const split = panels && panels.splitGpuThrottleReasonsR829;
check('панель экспортирует splitGpuThrottleReasonsR829', typeof split === 'function');

if (typeof split === 'function') {
  // 1. Живой снимок стенда: mask=1 → ["gpu_idle"] → НЕ тревога.
  const idle = split(['gpu_idle']);
  check('gpu_idle не считается троттлингом', idle.active.length === 0, JSON.stringify(idle));
  check('gpu_idle виден как благоприятная причина', idle.benign.length === 1 && idle.benign[0] === 'gpu_idle');

  // 2. Настоящие причины — тревога.
  const thermal = split(['hw_thermal_slowdown']);
  check('hw_thermal_slowdown — тревога', thermal.active.length === 1 && thermal.active[0] === 'hw_thermal_slowdown');
  check('hw_slowdown — тревога', split(['hw_slowdown']).active.length === 1);
  check('sw_power_cap — тревога', split(['sw_power_cap']).active.length === 1);
  check('hw_power_brake_slowdown — тревога', split(['hw_power_brake_slowdown']).active.length === 1);

  // 3. Смешанный список: тревога по активной, idle — только сноска.
  const mixed = split(['gpu_idle', 'hw_thermal_slowdown']);
  check('смешанный список разделён', mixed.active.length === 1 && mixed.benign.length === 1, JSON.stringify(mixed));

  // 4. Неизвестная причина не проглатывается (fail-open).
  const unknown = split(['brand_new_reason']);
  check('неизвестная причина трактуется как тревога', unknown.active.length === 1, JSON.stringify(unknown));

  // 5. Пустые/битые входы не ломают.
  check('пустой список → пусто', split([]).active.length === 0 && split([]).benign.length === 0);
  check('null → пусто', split(null).active.length === 0);
  check('пустые строки игнорируются', split(['', '   ']).active.length === 0 && split(['', '   ']).benign.length === 0);
}

// --- проводка в рендерере: баннер и 🔥 строятся по active -------------------
const src = fs.readFileSync(RENDERER, 'utf8');
check('рендерер берёт splitGpuThrottleReasonsR829 из панели',
  src.indexOf('var splitGpuThrottleReasonsR829 = panels.splitGpuThrottleReasonsR829;') >= 0);
check('рендерер разбирает причины перед баннером',
  /var gpuSplit = splitGpuThrottleReasonsR829\(gpuReasons\);/.test(src));
check('баннер троттлинга — по активным причинам',
  /if \(gpuSplit\.active\.length\) \{[\s\S]{0,400}monitor\.alert\.gpuThrottle/.test(src));
check('старое условие «любая причина = тревога» удалено',
  src.indexOf('if (gpuReasons.length) {') < 0,
  'в файле остался баннер по длине списка причин');
check('🔥 у температуры только за активный троттлинг',
  src.indexOf("(active.length ? ' 🔥' : '')") >= 0);
check('благоприятная причина показывается сноской, а не пожаром',
  /benign\.length\) parts\.push\(T\('monitor\.gpu\.throttleNone'\) \+ ' \(' \+ T\('monitor\.gpu\.throttleIdle'\)/.test(src));

// --- i18n: подсказка есть в обоих языках -----------------------------------
const ru = fs.readFileSync(RU, 'utf8');
const en = fs.readFileSync(EN, 'utf8');
check('ru: monitor.gpu.throttleIdle есть', ru.indexOf('"monitor.gpu.throttleIdle"') >= 0);
check('en: monitor.gpu.throttleIdle есть', en.indexOf('"monitor.gpu.throttleIdle"') >= 0);

if (failures > 0) {
  console.log('\nR829: ' + failures + ' проверок упало');
  process.exit(1);
}
console.log('\nR829: все проверки прошли');
