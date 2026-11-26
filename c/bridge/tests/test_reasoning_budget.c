// test_reasoning_budget.c — R784 (2026-11-27): ctest для чистой логики бюджета
// размышлений (c/bridge/reasoning_budget.c).
//
// ЗАЧЕМ. Механизм меняет содержимое ответа (принудительно закрывает блок
// размышлений), и ошибка здесь выглядит как «модель испортила ответ», а не как
// сбой. Проверяем ровно те свойства, на которые опирается цикл генерации:
//   1) бюджет выключен (-1) — контроллер не влияет ни на что;
//   2) бюджет исчерпан — выдаётся маркер закрытия и только он;
//   3) модель сама закрыла блок раньше бюджета — форсирования нет;
//   4) budget=0 — «думать нельзя», маркер идёт первым же токеном;
//   5) бюджет выключен при отсутствии последовательности закрытия (форсировать
//      нечем — блок остался бы открытым, это хуже, чем не вмешиваться).
//
// Запуск: ctest -R test_reasoning_budget --output-on-failure
#include "reasoning_budget.h"

#include <stdio.h>

static int failures = 0;
static int checks = 0;

static void check(int cond, const char* what) {
    checks++;
    if (!cond) {
        failures++;
        printf("  FAIL %s\n", what);
    } else {
        printf("  ok   %s\n", what);
    }
}

// Маркеры в тесте — абстрактные «токены»: логике всё равно, что за ними стоит.
static const int32_t kStart[] = {10, 11};   // например, "<", "think>"
static const int32_t kEnd[] = {20, 21};     // "</think>"
static const int32_t kForce[] = {20, 21};   // закрываем тем же маркером

// feed_counting — подать n токенов «размышлений» и вернуть, сколько токенов
// контроллер потребует форсировать после этого.
static int feed_counting(bridge_reasoning_budget* rb, int n, int32_t token) {
    for (int i = 0; i < n; i++) {
        bridge_reasoning_budget_on_token(rb, token);
    }
    int forced = 0;
    int32_t tok = 0;
    while (bridge_reasoning_budget_should_force(rb, &tok)) {
        bridge_reasoning_budget_on_token(rb, tok);
        forced++;
    }
    return forced;
}

int main(void) {
    printf("reasoning_budget\n");

    // 1) Бюджет выключен: ни счётчиков, ни форсирования.
    {
        bridge_reasoning_budget rb;
        bridge_reasoning_budget_init(&rb, -1, 1, kStart, 2, kEnd, 2, kForce, 2);
        int32_t tok = 0;
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 0,
              "бюджет -1: форсирования нет");
        bridge_reasoning_budget_on_token(&rb, 77);
        check(rb.counted == 0, "бюджет -1: токены не считаются");
        check(bridge_reasoning_budget_forcing(&rb) == 0, "бюджет -1: цикл не продлевается");
    }

    // 2) Промпт открыл блок, бюджет 3: три токена размышлений, затем маркер.
    {
        bridge_reasoning_budget rb;
        bridge_reasoning_budget_init(&rb, 3, 1, kStart, 2, kEnd, 2, kForce, 2);
        int forced = feed_counting(&rb, 3, 100);
        check(rb.counted == 3, "бюджет 3: насчитано ровно 3 токена размышлений");
        check(forced == 2, "бюджет 3: выданы 2 токена закрывающего маркера");
        check(rb.forced_used == 1, "бюджет 3: факт форсирования зафиксирован");
        int32_t tok = 0;
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 0,
              "бюджет 3: после маркера генерация продолжается свободно");
        check(bridge_reasoning_budget_forcing(&rb) == 0, "бюджет 3: продление цикла снято");
    }

    // 3) Модель закрыла блок сама до бюджета — вмешиваться нельзя.
    {
        bridge_reasoning_budget rb;
        bridge_reasoning_budget_init(&rb, 10, 1, kStart, 2, kEnd, 2, kForce, 2);
        bridge_reasoning_budget_on_token(&rb, 100);
        bridge_reasoning_budget_on_token(&rb, 101);
        bridge_reasoning_budget_on_token(&rb, 20);
        bridge_reasoning_budget_on_token(&rb, 21); // естественный конец блока
        int32_t tok = 0;
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 0,
              "естественный конец блока: форсирования нет");
        check(rb.forced_used == 0, "естественный конец блока: факт форсирования не выставлен");
    }

    // 4) budget=0: закрываем немедленно, первый же токен — маркер.
    {
        bridge_reasoning_budget rb;
        bridge_reasoning_budget_init(&rb, 0, 1, kStart, 2, kEnd, 2, kForce, 2);
        int32_t tok = 0;
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 1 && tok == 20,
              "budget=0: первый токен — начало закрывающего маркера");
        bridge_reasoning_budget_on_token(&rb, tok);
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 1 && tok == 21,
              "budget=0: второй токен — конец маркера");
        bridge_reasoning_budget_on_token(&rb, tok);
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 0,
              "budget=0: после маркера свободная генерация");
        check(rb.counted == 0, "budget=0: токенов размышлений не было");
    }

    // 5) Нет последовательности закрытия — бюджет не применяем (иначе блок
    //    остался бы открытым, и следующий ход получил бы испорченную историю).
    {
        bridge_reasoning_budget rb;
        bridge_reasoning_budget_init(&rb, 5, 1, kStart, 2, kEnd, 2, NULL, 0);
        int32_t tok = 0;
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 0,
              "без маркера закрытия: форсирования нет");
        bridge_reasoning_budget_on_token(&rb, 100);
        check(rb.counted == 0, "без маркера закрытия: токены не считаются");
    }

    // 6) Начало блока приходит В ВЫВОДЕ (промпт блок не открыл): counting
    //    включается только после маркера, токены до него не считаются.
    {
        bridge_reasoning_budget rb;
        bridge_reasoning_budget_init(&rb, 2, 0, kStart, 2, kEnd, 2, kForce, 2);
        bridge_reasoning_budget_on_token(&rb, 10);
        check(rb.counted == 0, "до маркера начала токены не считаются");
        bridge_reasoning_budget_on_token(&rb, 11); // маркер начала
        bridge_reasoning_budget_on_token(&rb, 100);
        bridge_reasoning_budget_on_token(&rb, 101);
        int32_t tok = 0;
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 1,
              "после маркера начала и 2 токенов бюджет срабатывает");
    }

    // 7) Последовательность длиннее BRIDGE_RB_MAX_SEQ не применяется.
    {
        int32_t too_long[BRIDGE_RB_MAX_SEQ + 2];
        for (int i = 0; i < BRIDGE_RB_MAX_SEQ + 2; i++) {
            too_long[i] = 500 + i;
        }
        bridge_reasoning_budget rb;
        bridge_reasoning_budget_init(&rb, 3, 1, kStart, 2, kEnd, 2,
                                     too_long, BRIDGE_RB_MAX_SEQ + 2);
        int32_t tok = 0;
        check(bridge_reasoning_budget_should_force(&rb, &tok) == 0,
              "слишком длинный маркер: контроллер выключается, а не форсирует обрезок");
    }

    printf("reasoning_budget: checks=%d failures=%d\n", checks, failures);
    if (failures != 0) {
        printf("РЕЗУЛЬТАТ: ПРОВАЛ\n");
        return 1;
    }
    printf("РЕЗУЛЬТАТ: ок\n");
    return 0;
}
