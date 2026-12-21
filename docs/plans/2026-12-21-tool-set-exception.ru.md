# R1062 — model-facing tool set: явное исключение для балансерных инструментов

**Статус:** выполнено. Цель — зафиксировать плановое исключение: модель
получает клиентские инструменты **плюс** разрешённые инструменты, которыми
владеет и которые исполняет балансер, и ровно их объединение.

## 1. Инвариант

`model-facing tools = client tools ∪ eligible balancer-owned tools`

- клиентские имена, описания, JSON Schema не меняются;
- балансерные инструменты добавляются один раз, без потерь и дублей;
- если клиент уже объявил инструмент с тем же именем, набор инъекции
  балансера не добавляется;
- вызовы балансерных инструментов исполняет балансер, а не клиент;
- 6 клиентских + 3 балансерных = **9** model-facing; 8 или 10 — дефект;
- на generic-пути `/api/chat` для этого нужен `LB_ONE_INFERENCE=1`; на
  `/v1/chat/completions` свой гейт поверхности.

## 2. Чек-лист

- [x] `AGENTS.md`: P-2 дополнен явным исключением и требованием точного
  объединения.
- [x] `docs/architecture/agent-protocol-contract.{ru,en}.md`: I-12, §6.4,
  правка §6.2/§3, аудит и observability.
- [x] `docs/architecture/feature-switches.{ru,en}.md`: `LB_ONE_INFERENCE`
  описывает и image-, и UniMate-инструменты на generic-пути.
- [x] Balancer regression test: 6 клиентских Cline-инструментов + 3 UniMate
  = 9 уникальных имён на OpenAI и Ollama-поверхностях
  (`TestR1062ClientSixPlusUniMateThreeExact`).
- [x] Live-проверка на текущем хосте, Qwen3.8-9B:
  - `/v1/chat/completions`: 6 клиентских → worker `R434 tools=9`,
    `prompt fingerprint tools=9`;
  - `/api/chat` при временно включённом `LB_ONE_INFERENCE=1`: worker
    `tools=9`; фактический `<tools>`-блок prompt содержит ровно 9 уникальных
    имён: 6 Cline + `list_animation_rigs`, `generate_animation`,
    `get_animation_job`; модель перечислила все 9;
  - `/api/chat` при исходном `LB_ONE_INFERENCE=0`: worker `tools=6` —
    историческое поведение generic-пути, инъекция не запланирована;
  - `LB_IMAGE_TOOL_INJECT=off`, поэтому image-инструменты в этой проверке
    отсутствуют.
- [x] Финальные Go/docs gates и коммит: `go test ... TestR1062...` — OK;
  `verify-doc-pairs` / `verify-docs-complete` / `check_docs_claims` — 0/0/0.
  `LB_ONE_INFERENCE` возвращён в исходное `0` после live-проверки.

## 3. Что не менялось

- Код инъекции image/UniMate-инструментов не менялся.
- Значение `LB_ONE_INFERENCE` по умолчанию не менялось; для live-проверки
  использовался временный hot-override, исходное значение восстановлено.
- Клиентские `tools[]` и их схемы не переписывались.

## 4. Ссылки

- [AGENTS.md](../../AGENTS.md)
- [Agent Tool Contract (RU)](../architecture/agent-protocol-contract.ru.md)
- [Agent Tool Contract (EN)](../architecture/agent-protocol-contract.md)
- [Feature switches (RU)](../architecture/feature-switches.ru.md)
- [Предыдущий план R1052](2026-12-21-agent-protocol-rules.ru.md)
