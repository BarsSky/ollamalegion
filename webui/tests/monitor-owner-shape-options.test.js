#!/usr/bin/env node
/*
 * monitor-owner-shape-options.test.js — R910.
 *
 * Проверяет чистый сборщик options для формы shape владельца в Monitor:
 * пустые поля не отправляются, числовые/булевы/JSON-значения приводятся к
 * Ollama-формату, ошибки возвращаются кодом (перевод — в init.js).
 */
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const ROOT = path.resolve(__dirname, '..', '..');
const SRC = path.join(ROOT, 'webui', 'js', 'monitor', 'owner-shape.js');

const sandbox = { window: {}, console };
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(SRC, 'utf8'), sandbox, { filename: SRC });
const build = sandbox.window.MonitorApp.buildOwnerShapeOptions;
assert.strictEqual(typeof build, 'function', 'buildOwnerShapeOptions не определена');

function check(name, fn) {
  fn();
  console.log('  ok  ' + name);
}

check('пустая форма → empty', () => {
  assert.deepEqual(build({}), { error: 'empty' });
  assert.deepEqual(build({ batch: ' ', gpu: '', kv: '', advanced: '\n' }), { error: 'empty' });
});

check('все поля собираются в Ollama options', () => {
  const got = build({
    batch: '1024',
    gpu: '12',
    kv: 'q4_0',
    flash: '1',
    mmap: 'false',
    advanced: '{"n_ubatch":256}'
  });
  assert.deepEqual(got, {
    options: {
      num_batch: 1024,
      num_gpu: 12,
      kv_cache_type: 'q4_0',
      flash_attn: 1,
      use_mmap: false,
      advanced: { n_ubatch: 256 }
    }
  });
});

check('flash=-1 и mmap=true допустимы', () => {
  assert.deepEqual(build({ flash: '-1', mmap: 'true' }), {
    options: { flash_attn: -1, use_mmap: true }
  });
});

check('некорректные значения отклоняются кодом', () => {
  for (const [values, want] of [
    [{ batch: '0' }, 'batch'],
    [{ batch: '1.5' }, 'batch'],
    [{ gpu: '-1' }, 'gpu'],
    [{ gpu: 'abc' }, 'gpu'],
    [{ kv: 'f32' }, 'kv'],
    [{ flash: '2' }, 'flash'],
    [{ mmap: 'yes' }, 'mmap'],
    [{ advanced: '[]' }, 'advanced'],
    [{ advanced: '{broken' }, 'advanced']
  ]) {
    assert.deepEqual(build(values), { error: want }, JSON.stringify(values));
  }
});

console.log('monitor owner-shape options: OK');

