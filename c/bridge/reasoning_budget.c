//go:build !llama_stub

// reasoning_budget.c — R784 (2026-11-27): контроллер бюджета размышлений.
//
// Чистая логика без llama.cpp: последовательности токенов приходят снаружи
// (их готовит bridge.c по текстовым маркерам), поэтому файл проверяется
// standalone-тестом c/bridge/tests/test_reasoning_budget.c.
//
// СОСТОЯНИЯ
//   DONE      — бюджет выключен (budget < 0) либо уже отработал; цикл ничего
//               не делает, стоимость = одно сравнение на токен.
//   IDLE      — ждём начальный маркер (промпт НЕ открыл блок размышлений).
//   COUNTING  — внутри размышлений: считаем токены, ждём естественный конец.
//   FORCING   — бюджет исчерпан: выдаём последовательность закрытия по одному
//               токену, остальные сэмплированные токены отбрасываются.
//
// ПОЧЕМУ СЧЁТЧИК, А НЕ ОБРЕЗКА n_predict. n_predict — бюджет ВСЕГО ответа,
// включая размышления. Нужен ровно один порог «сколько модель может думать»,
// независимый от длины ответа; иначе клиент обязан сам знать магическое число.
#include "reasoning_budget.h"

#include <string.h>

// seq_tail_matches — совпадает ли конец скользящего окна с последовательностью.
//
// Окно хранит последние n_window токенов; сравниваем ровно n токенов с хвостом.
// Возвращает 1 при совпадении (и n > 0 и n <= n_window).
static int seq_tail_matches(const bridge_reasoning_budget* rb, const int32_t* seq, int n) {
    if (n <= 0 || n > BRIDGE_RB_MAX_SEQ || n > rb->n_window) {
        return 0;
    }
    for (int i = 0; i < n; i++) {
        if (rb->window[rb->n_window - n + i] != seq[i]) {
            return 0;
        }
    }
    return 1;
}

// window_push — добавить токен в скользящее окно (старые вытесняются).
static void window_push(bridge_reasoning_budget* rb, int32_t token) {
    if (rb->n_window < BRIDGE_RB_MAX_SEQ) {
        rb->window[rb->n_window++] = token;
        return;
    }
    // Окно заполнено: сдвигаем влево и пишем в конец. Размер фиксирован —
    // больше BRIDGE_RB_MAX_SEQ токенов для распознавания не нужно.
    memmove(rb->window, rb->window + 1, (size_t)(BRIDGE_RB_MAX_SEQ - 1) * sizeof(int32_t));
    rb->window[BRIDGE_RB_MAX_SEQ - 1] = token;
}

// window_reset — забыть накопленный хвост. Нужен после срабатывания маркера:
// иначе те же токены снова совпадут с последовательностью (маркер начала не
// должен считаться маркером конца и наоборот).
static void window_reset(bridge_reasoning_budget* rb) {
    rb->n_window = 0;
}

// copy_seq — скопировать последовательность с ограничением BRIDGE_RB_MAX_SEQ.
//
// Последовательность длиннее лимита НЕ применяется: обрезанная последовательность
// совпала бы не там, где надо, и форсирование выдало бы модели мусор.
static int copy_seq(int32_t* dst, const int32_t* src, int n) {
    if (src == NULL || n <= 0) {
        return 0;
    }
    if (n > BRIDGE_RB_MAX_SEQ) {
        return 0;
    }
    memcpy(dst, src, (size_t)n * sizeof(int32_t));
    return n;
}

// enter_forcing — перейти к выдаче закрывающей последовательности.
static void enter_forcing(bridge_reasoning_budget* rb) {
    rb->state = BRIDGE_RB_FORCING;
    rb->force_pos = 0;
    rb->forced_used = 1;
}

void bridge_reasoning_budget_init(bridge_reasoning_budget* rb, int budget, int starts_inside,
                                  const int32_t* start, int n_start,
                                  const int32_t* end, int n_end,
                                  const int32_t* force, int n_force) {
    if (rb == NULL) {
        return;
    }
    memset(rb, 0, sizeof(*rb));
    rb->budget = budget;
    rb->state = BRIDGE_RB_DONE;

    // Бюджет выключен — контроллер не должен даже считать окно.
    if (budget < 0) {
        return;
    }
    // Нечего форсировать: без маркера закрытия бюджет размышлений применить
    // нельзя (см. комментарий в заголовке — иначе блок останется открытым).
    rb->n_force = copy_seq(rb->force, force, n_force);
    if (rb->n_force == 0) {
        rb->state = BRIDGE_RB_DONE;
        return;
    }
    rb->n_start = copy_seq(rb->start, start, n_start);
    rb->n_end = copy_seq(rb->end, end, n_end);
    rb->state = starts_inside ? BRIDGE_RB_COUNTING : BRIDGE_RB_IDLE;

    // budget == 0 — «закрыть немедленно». Если блок уже открыт промптом, первый
    // же шаг обязан выдать маркер закрытия, а не дать модели подумать.
    if (budget == 0 && starts_inside) {
        enter_forcing(rb);
    }
}

int bridge_reasoning_budget_should_force(const bridge_reasoning_budget* rb, int32_t* out_token) {
    if (rb == NULL || rb->state != BRIDGE_RB_FORCING) {
        return 0;
    }
    if (rb->force_pos < 0 || rb->force_pos >= rb->n_force) {
        return 0;
    }
    if (out_token != NULL) {
        *out_token = rb->force[rb->force_pos];
    }
    return 1;
}

void bridge_reasoning_budget_on_token(bridge_reasoning_budget* rb, int32_t token) {
    if (rb == NULL || rb->state == BRIDGE_RB_DONE) {
        return;
    }

    // Форсированный токен уже выдан — этот шаг принадлежит нам, а не модели:
    // ни считать его размышлением, ни искать в нём маркеры не нужно.
    if (rb->state == BRIDGE_RB_FORCING) {
        rb->force_pos++;
        if (rb->force_pos >= rb->n_force) {
            rb->state = BRIDGE_RB_DONE;
        }
        return;
    }

    window_push(rb, token);

    if (rb->state == BRIDGE_RB_IDLE) {
        if (rb->n_start > 0 && seq_tail_matches(rb, rb->start, rb->n_start)) {
            rb->state = BRIDGE_RB_COUNTING;
            rb->counted = 0;
            rb->forced_used = 0;
            window_reset(rb);
            // budget == 0 и блок только что открылся моделью — закрываем сразу.
            if (rb->budget == 0) {
                enter_forcing(rb);
            }
        }
        return;
    }

    // COUNTING: сначала проверяем естественный конец (модель сама закрыла блок
    // до бюджета — форсировать ничего не нужно), и только потом считаем токен.
    if (rb->n_end > 0 && seq_tail_matches(rb, rb->end, rb->n_end)) {
        rb->state = BRIDGE_RB_DONE;
        window_reset(rb);
        return;
    }
    rb->counted++;
    if (rb->budget > 0 && rb->counted >= rb->budget) {
        enter_forcing(rb);
    }
}

int bridge_reasoning_budget_forcing(const bridge_reasoning_budget* rb) {
    if (rb == NULL || rb->state != BRIDGE_RB_FORCING) {
        return 0;
    }
    return rb->force_pos < rb->n_force;
}

int bridge_reasoning_budget_force_len(const bridge_reasoning_budget* rb) {
    if (rb == NULL) {
        return 0;
    }
    return rb->n_force;
}
