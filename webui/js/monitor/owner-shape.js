// js/monitor/owner-shape.js — R910: pure builder for the Monitor owner-shape form.
//
// Форма собирает только заданные оператором поля (пустые = «не менять») и
// отдаёт их в том же Ollama-формате, который понимает ExtractRequestLoadParams.
// Валидация здесь не зависит от DOM — её можно проверять Node-тестом.
// Ошибка возвращается кодом; перевод делает init.js.
(function() {
  'use strict';

  var MA = window.MonitorApp = window.MonitorApp || {};

  MA.buildOwnerShapeOptions = function(values) {
    var v = values || {};
    var out = {};
    function raw(name) {
      return v[name] == null ? '' : String(v[name]).trim();
    }

    var batch = raw('batch');
    if (batch !== '') {
      var b = Number(batch);
      if (!Number.isInteger(b) || b < 1) return { error: 'batch' };
      out.num_batch = b;
    }

    var gpu = raw('gpu');
    if (gpu !== '') {
      var g = Number(gpu);
      if (!Number.isInteger(g) || g < 0) return { error: 'gpu' };
      out.num_gpu = g;
    }

    var kv = raw('kv');
    if (kv !== '') {
      if (kv !== 'f16' && kv !== 'q8_0' && kv !== 'q4_0') return { error: 'kv' };
      out.kv_cache_type = kv;
    }

    var flash = raw('flash');
    if (flash !== '') {
      var f = Number(flash);
      if (f !== -1 && f !== 0 && f !== 1) return { error: 'flash' };
      out.flash_attn = f;
    }

    var mmap = raw('mmap');
    if (mmap !== '') {
      if (mmap !== 'true' && mmap !== 'false') return { error: 'mmap' };
      out.use_mmap = mmap === 'true';
    }

    var adv = raw('advanced');
    if (adv !== '') {
      var parsed;
      try {
        parsed = JSON.parse(adv);
      } catch (e) {
        return { error: 'advanced' };
      }
      if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
        return { error: 'advanced' };
      }
      out.advanced = parsed;
    }

    if (Object.keys(out).length === 0) return { error: 'empty' };
    return { options: out };
  };
})();
