// gguf-sampling-table-columns-r1124.test.js — R1124.
//
// ЖИВОЙ ДЕФЕКТ: таблица рекомендаций сэмплинга имеет четыре колонки, а общие
// правила .gguf-mp-table задавали ширину только первым трём (42/24/34).
// При table-layout:fixed четвёртая колонка с input выезжала за карточку.
//
// Запуск: node webui/js/modules/gguf-sampling-table-columns-r1124.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const css = fs.readFileSync(path.join(__dirname, '..', '..', 'css', 'components.css'), 'utf8');
const js = fs.readFileSync(path.join(__dirname, 'gguf-detail-params.js'), 'utf8');

function widthsFor(tableClass) {
  const re = new RegExp('\\.' + tableClass + '\\s+th:nth-child\\((\\d+)\\)[^{]*\\{[^}]*width:\\s*([^;]+);', 'g');
  const out = [];
  let m;
  while ((m = re.exec(css)) !== null) out.push({ n: parseInt(m[1], 10), width: m[2].trim() });
  return out.sort((a, b) => a.n - b.n);
}

const widths = widthsFor('gguf-mp-sampling-table');
assert.strictEqual(widths.length, 4, 'в CSS нет четырёх отдельных ширин для .gguf-mp-sampling-table');
assert.deepStrictEqual(widths.map(x => x.n), [1, 2, 3, 4], 'ширины должны идти с 1-й по 4-ю колонку');
assert.ok(widths.every(x => /^\d+(\.\d+)?%$/.test(x.width)), 'ширины должны быть заданы в процентах');
const total = widths.reduce((s, x) => s + parseFloat(x.width), 0);
assert.ok(total <= 100, 'сумма ширин ' + total + '% > 100% — колонка снова вылезет за таблицу');

assert.ok(js.includes('gguf-mp-table gguf-mp-sampling-table'), 'рендер не содержит класс gguf-mp-sampling-table');
assert.ok(js.includes('gguf-mp-sampling-field'), 'рендер не содержит поле рекомендации');
assert.ok(/\.gguf-mp-sampling-table\s+\.gguf-mp-sampling-field\s*\{[^}]*min-width:\s*0/.test(css),
    'нет min-width:0 у input — input может распереть ячейку');
assert.ok(/\.gguf-mp-sampling-table\s+\.gguf-mp-sampling-field\s*\{[^}]*width:\s*100%/.test(css),
    'нет width:100% у input внутри колонки');
assert.ok(/\.gguf-mp-sampling-table\s+\.gguf-mp-sampling-field\s*\{[^}]*box-sizing:\s*border-box/.test(css),
    'нет box-sizing:border-box — padding вылезет за ширину');

console.log('OK: 4 колонки, сумма ' + total + '%, input ограничен ячейкой');
