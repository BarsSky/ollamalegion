// reasoning_budget.h — R784 (2026-11-27): бюджет размышлений с
// ПРИНУДИТЕЛЬНЫМ закрытием блока.
//
// ЗАЧЕМ. Размышления расходуют тот же num_predict, что и видимый ответ, и
// пишутся первыми. Клиентский «короткий» бюджет при включённых размышлениях
// означает не короткий ответ, а пустой: модель упирается в лимит внутри
// thinking-блока и отдаёт done_reason=length без content (живой замер: think:true
// + num_predict=400 → 1752 символа размышлений, 0 видимого ответа). R783 лечил
// последствия (подъём бюджета + повтор без размышлений), но это два прохода и
// лишние токены.
//
// ЧТО ДЕЛАЕМ ЗДЕСЬ. Ровно то, что делает llama.cpp флагом --reasoning-budget
// (см. его common/reasoning-budget.h): считаем токены ВНУТРИ блока размышлений,
// и когда бюджет исчерпан — ПРИНУДИТЕЛЬНО выдаём последовательность закрытия
// (обычно `</think>`), после чего модель продолжает уже видимый ответ. Один
// проход, без повтора, бюджета хватает и на размышления, и на ответ.
//
// РЕАЛИЗАЦИЯ. llama.cpp форсирует токены сэмплером (логиты всех прочих токенов
// → -inf). У нас форсирование делает сам цикл генерации: перед отправкой токена
// в KV-кэш он подменяется на следующий токен последовательности закрытия.
// Наблюдаемое поведение то же (клиент получает маркер и ответ), но не нужно
// вклиниваться в цепочку сэмплеров.
//
// ФАЙЛ НАМЕРЕННО БЕЗ llama.cpp: это чистая логика, её проверяет
// c/bridge/tests/test_reasoning_budget.c без GPU и без модели.
#pragma once

#include <stdint.h>

// BRIDGE_RB_MAX_SEQ — сколько токенов может занимать одна последовательность.
// Реальные маркеры: `</think>` (2-4 токена), `<channel|>` (1-2),
// `<|end_of_thought|>` (1), `\n<channel|>` (2-3). Восьми хватает с запасом;
// последовательность длиннее лимита не применяется (лучше не форсировать, чем
// форсировать обрезанный маркер).
#define BRIDGE_RB_MAX_SEQ 8

typedef enum {
    // BRIDGE_RB_DONE — бюджет выключен или уже отработал: контроллер не влияет
    // ни на что (нулевые накладные расходы в горячем цикле).
    BRIDGE_RB_DONE = 0,
    // BRIDGE_RB_IDLE — ждём маркер начала размышлений (промпт НЕ открыл блок).
    BRIDGE_RB_IDLE = 1,
    // BRIDGE_RB_COUNTING — внутри размышлений, считаем токены.
    BRIDGE_RB_COUNTING = 2,
    // BRIDGE_RB_FORCING — бюджет исчерпан, выдаём последовательность закрытия.
    BRIDGE_RB_FORCING = 3
} bridge_reasoning_budget_state;

typedef struct {
    int state;              // bridge_reasoning_budget_state
    int budget;             // -1 = выключено, 0 = сразу закрыть, N > 0 = токенов
    int counted;            // сколько токенов размышлений насчитано
    int force_pos;          // сколько токенов закрытия уже выдано
    int forced_used;        // 1 = бюджет реально сработал (для диагностики)
    int n_start, n_end, n_force;
    int32_t start[BRIDGE_RB_MAX_SEQ];  // начало блока (может быть пустым)
    int32_t end[BRIDGE_RB_MAX_SEQ];    // естественный конец блока
    int32_t force[BRIDGE_RB_MAX_SEQ];  // что выдать, когда бюджет кончился
    // Скользящее окно последних токенов — для распознавания последовательностей.
    int32_t window[BRIDGE_RB_MAX_SEQ];
    int n_window;
} bridge_reasoning_budget;

// bridge_reasoning_budget_init — настроить контроллер на один запрос.
//
//   budget        — -1 выключено, 0 «закрыть немедленно», N > 0 токенов на размышления
//   starts_inside — 1, если промпт уже открыл блок (шаблон дописал `<think>` в конец):
//                   тогда counting начинается сразу, без ожидания маркера
//   start/end/force — последовательности токенов (могут быть NULL при n = 0)
//
// Если последовательность закрытия пуста — форсировать нечего, контроллер
// выключается: молча «съесть» размышления, не закрыв блок, значило бы испортить
// промпт следующего хода.
void bridge_reasoning_budget_init(bridge_reasoning_budget* rb, int budget, int starts_inside,
                                  const int32_t* start, int n_start,
                                  const int32_t* end, int n_end,
                                  const int32_t* force, int n_force);

// bridge_reasoning_budget_should_force — перед отправкой следующего токена:
// нужно ли подменить сэмплированный токен. Возвращает 1 и кладёт токен в
// out_token, если контроллер в состоянии FORCING.
int bridge_reasoning_budget_should_force(const bridge_reasoning_budget* rb, int32_t* out_token);

// bridge_reasoning_budget_on_token — сообщить контроллеру, какой токен реально
// уходит в модель (после возможной подмены). Обновляет состояние и счётчики.
void bridge_reasoning_budget_on_token(bridge_reasoning_budget* rb, int32_t token);

// bridge_reasoning_budget_forcing — остаётся ли выдать форсированные токены.
// Цикл генерации по этому флагу решает, продолжать ли работу после n_predict:
// закрывающий маркер обязан долететь до клиента, иначе ход выглядит обрывом.
int bridge_reasoning_budget_forcing(const bridge_reasoning_budget* rb);

// bridge_reasoning_budget_force_len — длина последовательности закрытия
// (сколько токенов нужно дополнительно к n_predict, если бюджет сработает).
int bridge_reasoning_budget_force_len(const bridge_reasoning_budget* rb);
