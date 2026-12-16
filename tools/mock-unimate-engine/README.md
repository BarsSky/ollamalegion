# mock-unimate-engine

Мок `unimate-engine` на стандартной библиотеке Python (без GPU, torch, bpy и
весов). Повторяет протокол `http_json` из `docs/features/unimate.ru.md` §5 и
нужен для сквозных проверок воркера/балансера/WebUI:

- `GET /health`;
- `POST /preprocess` — mock-разметка: копирует GLB/подставляет заглушку,
  пишет `cond.npy`, `preview.png`, `summary.json` (лишь бы контракт воркера
  прошёл; реальную геометрию здесь не считают);
- `POST /generate` — NDJSON (по умолчанию) или один JSON-объект
  (`--single-object`): `progress` (`sampling`/`animating`), `done` с
  артефактами, `error`; пишет валидный анимированный GLB (1 skin, LINEAR,
  60 ключей), PNG-превью и FBX-заглушку при `format=glb+fbx`;
- `POST /cancel` — отмена в полёте (кроме `--no-cancel` → 404);
- `POST /load|/unload` — 200 (`--no-lifecycle` → 501);
- `POST /mode` — инъекции для проверок: `failNext`, `failCode`, `failMessage`,
  `omitArtifacts`, `delayMs`, `steps`.

```bash
python tools/mock-unimate-engine/server.py --port 18161 --token secret
```

Шаблон `mock-animation.glb` лежит рядом (его генерирует
`tools/unimate-fixtures/make_fixtures.py`). Промпт не логируется; в лог идут
только строки HTTP-запроса.

Сквозной сценарий без GPU: `scripts/unimate-mock-e2e-smoke.ps1` / `.py`.
