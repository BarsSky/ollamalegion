# R1092 — рекомендации сэмплинга модели

Статус: выполнено (2026-12-21), раскатано на стенд. Связанный контракт:
[model-sampling-recommendations.ru.md](../architecture/model-sampling-recommendations.ru.md).

## Зачем

На Qwen3.8-9B живой цикл `run_commands` с одинаковым пустым результатом
воспроизводился слишком быстро. Разбор:

- воркер R249 принудительно включал greedy на tool-follow-up, даже при
  клиентском sampling; карточка модели прямо предупреждает о repetition-loop
  при greedy;
- пустой успешный tool-результат не получал пояснения; отдельный
  диагностический прогон `model_sampling_ab_r1092` (8/8 greedy дали точный
  повторный вызов) подтвердил чувствительность модели;
- `options.*=0` от Cline — «не задано», поэтому рекомендация должна применяться
  только когда клиент не задал параметр явно.

## Решения

1. Рекомендации хранятся в `LlamaCppModelProfile.recommendedSampling`
   (`temperature`, `topP`, `topK`; указатели, явный 0 допустим). Поля
   request-time, перезагрузка модели не требуется.
2. Приоритет: явный sampling клиента → рекомендация → fallback воркера.
   Native `options.*=0` — «не задано»; явный 0 через top-level/OpenAI-поле или
   рекомендацию оператора. Отдельное поле/маркер для `options.top_p/top_k=0`
   не добавляется (решение пользователя: обсудить дополнительные параметры
   позже).
3. R249 остаётся fallback только без эффективного сэмплинга; его срабатывание
   пишется явной info-строкой `R249: tool follow-up greedy fallback...`.
4. Рекомендации отображаются в карточках Models и редактируются отдельным
   блоком WebUI; сохранение идёт `PUT` без `/apply`.
5. Пустой tool-результат/семантика адаптера — отдельная тема, в core не
   подменяется.

## Чек-лист

- [x] Тип `ModelSamplingRecommendation`, clone/validation; поле в профиле.
- [x] API profile `recommendedSampling`: presence/merge, явный 0, `null`,
  валидация; GET/PUT round-trip.
- [x] Балансер: инъекция в `/api/chat`, `/api/generate`,
  `/v1/chat/completions`, `/v1/completions`; явный клиент/0 wins;
  `messages`/`tools` не меняются.
- [x] Worker: `nativeChatHasExplicitSamplingR1092`,
  `openAIChatHasExplicitSamplingR1092`, R249 fallback с явным логом.
- [x] WebUI: строка рекомендаций в карточке, поля и кнопка сохранения без
  перезагрузки, обновление строки после сохранения/гидратации.
- [x] Go-тесты API/балансера/worker; WebUI-тест рекомендаций.
- [x] WebUI полный прогон: 265/265 зелёные; docs gates — 0/0/0. Go:
  новые API/балансер/worker-тесты и полный `internal/balancer` (350s),
  `internal/api`, `cmd/cppworker`, `internal/runtimeoverrides`, `pkg/types` —
  зелёные. Два устаревших per-model NCtx теста исправлены (`7ae5e64e`).
- [x] Сборка/раскатка: `balancer:r1092` (commit `2fb1f76f`), `webui:r1092`,
  `cppworker:gpu-muse15-cd2112-r1092` (commit `8dd96f0a`). Live-проверка:
  профиль Qwen 0.6/0.95/20, native Cline-like — `sampling resolved 0.6/0.95/20`,
  R249 false; явный top-level 0 — temp 0, R249 false; прямой вызов воркера —
  R249 true; OpenAI — 0.6/0.95/20; `StartedAt` воркера при PUT рекомендаций не
  изменился.
- [x] CHANGELOG/docs финальный статус.

## Ограничения

- Рекомендации — не safety net вместо R776; R776/R1091 продолжает ловить
  одинаковые вызовы.
- Явный ноль в native `options.*` остаётся Ollama-семантикой «не задано»;
  дополнительное top-level-поле для native `top_p/top_k` не вводилось
  (решение пользователя: обсудить дополнительные параметры позже). Явный
  `temperature: 0` на top-level и OpenAI-нули работают; native `top_p/top_k=0`
  рекомендации неотличимы от отсутствия.
- Второй стенд не затрагивается.
