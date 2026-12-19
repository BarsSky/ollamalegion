// test_chat_parse_r867.cpp - R867 (2026-12-09): структурный разбор ответа
// (content / reasoning_content / tool_calls) на РЕАЛЬНОМ chat-шаблоне модели.
//
// ЗАЧЕМ. До R867 воркер угадывал границы каналов текстом: держал вывод до
// закрывающего маркера размышлений (R190/R482), а на таймауте запечатывал
// content (R827). Живой архив A10 (2026-12-09, Qwen3.8-27B): 33 хода, во всех
// final_content_len=0; 8 ходов отдали клиенту 2 байта при 1.1-1.6 КБ текста в
// буфере. Каналы называет ШАБЛОН модели, а не наш парсер - llama.cpp строит из
// шаблона PEG-парсер (common_chat_session) и отдаёт каналы отдельными полями.
//
// ЧТО ПРОВЕРЯЕТСЯ. Шаблон Qwen3.8 (testdata/qwen38_9b_chat_template.jinja)
// загружается БЕЗ модели (common_chat_templates_init(nullptr, source) - как в
// upstream test-chat.cpp). Затем на строках-фикстурах, повторяющих ходы A10,
// проверяется разбор:
//   1. stop-ход: размышления + закрывающий маркер + видимый ответ;
//   2. ход с вызовом инструмента: проза до вызова, разметка вызова уходит в
//      tool_calls, а не в content;
//   3. длинные размышления (~3.4 КБ, как reasoning_chars_raw в архиве);
//   4. обрыв по бюджету: блок размышлений не закрыт - content обязан быть пуст,
//      размышления не должны утечь в ответ;
//   5. дельты: склейка дельт посимвольного потока совпадает с итоговыми полями
//      (это контракт стрима, на котором воркер отдаёт content сразу).
//   6. текстовый feed: токен-маркеры шаблона (при реальном словаре) не
//      разбирают сгенерированный текст без токенов; очистка specials обязательна
//      (исходный дефект Qwen4/Cline, R867-fix).
//
// R867-fix: ЖИВОЙ ДЕФЕКТ ВЫРАВНИВАНИЯ UTF-8. Если кусок текста заканчивается
// посреди многобайтового символа, частичный PEG-разбор на следующем куске
// переклассифицирует каналы (reasoning 1768 Б -> 0 и content 0 -> 1792, через
// кусок обратно), и склейка дельт даёт ПОВТОР (замер: сумма content_delta=70061
// при содержании 2940). Мост держит неполный UTF-8 хвост до следующего feed - в
// тесте это повторяет feed_streamed_r867, и проверка идёт на всех размерах куска.
//
// Запуск: ctest (CI job test-c-bridge) или вручную из c/bridge/tests/build:
//   ./test_chat_parse_r867 [путь_к_шаблону]
//
// Путь к шаблону по умолчанию задаётся CMake-определением
// TEST_CHAT_TEMPLATE_R867 (абсолютный путь в исходниках).

#include "chat.h"

#include <algorithm>
#include <cstdio>
#include <cstdlib>
#include <fstream>
#include <sstream>
#include <string>
#include <vector>

#ifndef TEST_CHAT_TEMPLATE_R867
#define TEST_CHAT_TEMPLATE_R867 "testdata/qwen38_9b_chat_template.jinja"
#endif

static int g_failures = 0;
static int g_checks   = 0;

#define CHECK(cond, ...)                                                          \
    do {                                                                          \
        g_checks++;                                                               \
        if (!(cond)) {                                                            \
            g_failures++;                                                         \
            std::fprintf(stderr, "FAIL %s:%d: %s — ", __FILE__, __LINE__, #cond); \
            std::fprintf(stderr, __VA_ARGS__);                                    \
            std::fprintf(stderr, "\n");                                           \
        }                                                                         \
    } while (0)

static bool contains(const std::string & haystack, const std::string & needle) {
    return haystack.find(needle) != std::string::npos;
}

static std::string trim(const std::string & s) {
    size_t b = s.find_first_not_of(" \t\r\n");
    if (b == std::string::npos) {
        return "";
    }
    size_t e = s.find_last_not_of(" \t\r\n");
    return s.substr(b, e - b + 1);
}

static std::string read_file(const std::string & path) {
    std::ifstream fin(path, std::ios::binary);
    if (!fin.is_open()) {
        std::fprintf(stderr, "FAIL: cannot open chat template: %s\n", path.c_str());
        std::exit(2);
    }
    std::ostringstream buf;
    buf << fin.rdbuf();
    return buf.str();
}

// utf8_complete_len_r867 - ТА ЖЕ функция, что в c/bridge/csrc/chat_parse.cpp
// (UTF-8-выравнивание входа парсера). Дублируется осознанно: тест проверяет
// контракт моста, а не его реализацию.
static size_t utf8_complete_len_r867(const std::string & s) {
    const size_t n = s.size();
    for (size_t back = 1; back <= 3 && back <= n; back++) {
        const unsigned char c = static_cast<unsigned char>(s[n - back]);
        if (c < 0x80) {
            return n;
        }
        if ((c & 0xC0) == 0xC0) {
            size_t need = 0;
            if ((c & 0xE0) == 0xC0) {
                need = 2;
            } else if ((c & 0xF0) == 0xE0) {
                need = 3;
            } else if ((c & 0xF8) == 0xF0) {
                need = 4;
            } else {
                return n;
            }
            return back < need ? n - back : n;
        }
    }
    return n;
}

// make_inputs_r867 - входы рендера/разбора: одно user-сообщение и два tools.
// reasoning_format = AUTO обязателен: при NONE auto-parser не извлекает
// reasoning_content вовсе (build_parser: extract_reasoning = format != NONE).
static common_chat_templates_inputs make_inputs_r867(const std::string & user_text, bool enable_thinking) {
    common_chat_templates_inputs inputs;
    common_chat_msg              user;
    user.role    = "user";
    user.content = user_text;
    inputs.messages.push_back(user);
    inputs.add_generation_prompt = true;
    inputs.use_jinja             = true;
    inputs.enable_thinking       = enable_thinking;
    inputs.reasoning_format      = COMMON_REASONING_FORMAT_AUTO;

    const std::string tools_json = R"([
        {"type":"function","function":{"name":"editor","description":"edit a file",
          "parameters":{"type":"object","properties":{
            "path":{"type":"string"},
            "old_text":{"type":"string"},
            "new_text":{"type":"string"}},
          "required":["path","old_text","new_text"]}}},
        {"type":"function","function":{"name":"read_files","description":"read files",
          "parameters":{"type":"object","properties":{"path":{"type":"string"}},
          "required":["path"]}}}
    ])";
    inputs.tools = common_chat_tools_parse_oaicompat(common_json::parse_no_throw(tools_json));
    return inputs;
}

struct parse_result_r867 {
    std::string                        content;
    std::string                        reasoning;
    std::string                        content_deltas;
    std::string                        reasoning_deltas;
    std::vector<common_chat_tool_call> tool_calls;
    size_t                             shrinks = 0;
    bool                               format_ok   = false;
    bool                               template_ok = false;
};

// feed_streamed_r867 - покормить сессию текстом кусками и склеить дельты ровно
// так же, как C-мост: compute_diffs(prev→cur) + удержание неполного UTF-8.
static parse_result_r867 feed_streamed_r867(
    const common_chat_templates_ptr &    tmpls,
    const common_chat_templates_inputs & inputs,
    const std::string &                  raw,
    size_t                               chunk_size) {
    parse_result_r867 out;
    common_chat_session session(tmpls.get(), nullptr, inputs, common_chat_session_params{});
    out.format_ok   = session.format() != COMMON_CHAT_FORMAT_CONTENT_ONLY;
    out.template_ok = session.has_template();

    common_chat_msg prev;
    common_chat_msg cur;
    std::string     pending;

    auto take_diffs = [&]() {
        for (const auto & d : common_chat_msg_diff::compute_diffs(prev, cur)) {
            out.content_deltas   += d.content_delta;
            out.reasoning_deltas += d.reasoning_content_delta;
        }
        if (cur.content.size() < prev.content.size() ||
            cur.reasoning_content.size() < prev.reasoning_content.size()) {
            out.shrinks++;
        }
        prev = cur;
    };

    size_t pos = 0;
    while (pos < raw.size()) {
        const size_t len  = std::min(chunk_size, raw.size() - pos);
        std::string  full = pending + raw.substr(pos, len);
        const size_t usable = utf8_complete_len_r867(full);
        pending             = full.substr(usable);
        full.resize(usable);
        common_chat_input in(full);
        cur = session.feed(in);
        take_diffs();
        pos += len;
    }
    cur = session.finish(common_chat_input(pending));
    take_diffs();

    out.content    = cur.content;
    out.reasoning  = cur.reasoning_content;
    out.tool_calls = cur.tool_calls;
    return out;
}

// ---------------------------------------------------------------- фикстуры
//
// Строки повторяют ходы из архива A10: шаблон Qwen3.8 открывает <think> в
// generation prompt, поэтому вывод модели начинается ВНУТРИ размышлений и
// содержит только закрывающий маркер (шаблон: content.split('</think>')).

static const char * TOOL_CALL_XML =
    "<tool_call>\n"
    "<function=editor>\n"
    "<parameter=path>\nd:\\cline-e2e-web\\public\\app.js\n</parameter>\n"
    "<parameter=old_text>\nconst version = 1;\n</parameter>\n"
    "<parameter=new_text>\nconst version = 2;\n</parameter>\n"
    "</function>\n"
    "</tool_call>";

static std::string reasoning_a10() {
    std::string r;
    for (int i = 0; i < 42; i++) {
        r += "Проверяю файл app.js: строка ";
        r += std::to_string(i);
        r += " соответствует ожидаемой, правка безопасна.\n";
    }
    return r;
}

static std::string content_a10() {
    std::string c;
    for (int i = 0; i < 60; i++) {
        c += "Готово: изменения внесены, проверка прошла успешно.\n";
    }
    return c;
}

// размеры куска: 1, 2, 3, 5, 17 - заведомо РЕЖУТ многобайтовые UTF-8 символы;
// именно на них частичный разбор разворачивал каналы до выравнивания в мосте.
static const size_t CHUNK_SIZES[] = { 1, 2, 3, 5, 17, 64 };

static void test_stop_turn(const common_chat_templates_ptr & tmpls) {
    const std::string reasoning = reasoning_a10();
    const std::string content   = content_a10();
    const std::string raw       = reasoning + "\n</think>\n\n" + content;

    for (size_t cs : CHUNK_SIZES) {
        auto r = feed_streamed_r867(tmpls, make_inputs_r867("обнови файл", true), raw, cs);
        CHECK(r.format_ok, "chunk=%zu: auto-parser не построен для шаблона Qwen3.8", cs);
        CHECK(r.template_ok, "chunk=%zu: сессия не видит шаблон", cs);
        CHECK(trim(r.reasoning) == trim(reasoning), "chunk=%zu: reasoning=%zu байт, ожидалось %zu",
              cs, r.reasoning.size(), reasoning.size());
        CHECK(trim(r.content) == trim(content), "chunk=%zu: content=%zu байт, ожидалось %zu",
              cs, r.content.size(), content.size());
        CHECK(r.tool_calls.empty(), "chunk=%zu: stop-ход дал %zu вызовов", cs, r.tool_calls.size());
        CHECK(r.shrinks == 0, "chunk=%zu: разбор откатывал канал %zu раз (дельты клиенту повторились бы)",
              cs, r.shrinks);
        CHECK(trim(r.content_deltas) == trim(r.content), "chunk=%zu: сумма content_delta=%zu != content=%zu",
              cs, r.content_deltas.size(), r.content.size());
        CHECK(trim(r.reasoning_deltas) == trim(r.reasoning), "chunk=%zu: сумма reasoning_delta=%zu != reasoning=%zu",
              cs, r.reasoning_deltas.size(), r.reasoning.size());
        CHECK(!contains(r.content, "Проверяю файл"), "chunk=%zu: размышления утекли в content", cs);
        CHECK(contains(r.content, "Готово:"), "chunk=%zu: видимый ответ потерян", cs);
    }
}

static void test_tool_call_turn(const common_chat_templates_ptr & tmpls) {
    const std::string reasoning = reasoning_a10();
    const std::string prose     = "Обновляю app.js: версия 1 → 2.\n\n";
    const std::string raw       = reasoning + "\n</think>\n\n" + prose + TOOL_CALL_XML;

    for (size_t cs : CHUNK_SIZES) {
        auto r = feed_streamed_r867(tmpls, make_inputs_r867("обнови файл", true), raw, cs);
        CHECK(r.format_ok, "chunk=%zu: auto-parser не построен", cs);
        CHECK(r.tool_calls.size() == 1, "chunk=%zu: tool_calls=%zu, ожидался 1 (вызов ушёл в текст?)",
              cs, r.tool_calls.size());
        if (r.tool_calls.size() == 1) {
            CHECK(r.tool_calls[0].name == "editor", "chunk=%zu: имя вызова=%s, ожидалось editor",
                  cs, r.tool_calls[0].name.c_str());
            CHECK(contains(r.tool_calls[0].arguments, "d:\\\\cline-e2e-web"),
                  "chunk=%zu: в аргументах нет пути: %s", cs, r.tool_calls[0].arguments.c_str());
            CHECK(contains(r.tool_calls[0].arguments, "const version = 2;"),
                  "chunk=%zu: в аргументах нет нового текста: %s", cs, r.tool_calls[0].arguments.c_str());
        }
        CHECK(trim(r.content) == trim(prose), "chunk=%zu: content=%zu байт, ожидалась проза до вызова (%zu)",
              cs, r.content.size(), prose.size());
        CHECK(!contains(r.content, "<tool_call>"), "chunk=%zu: разметка вызова осталась в content", cs);
        CHECK(!contains(r.content, "<parameter=path>"), "chunk=%zu: тело вызова осталось в content", cs);
        CHECK(trim(r.reasoning) == trim(reasoning), "chunk=%zu: reasoning=%zu байт, ожидалось %zu",
              cs, r.reasoning.size(), reasoning.size());
        CHECK(r.shrinks == 0, "chunk=%zu: разбор откатывал канал %zu раз", cs, r.shrinks);
        CHECK(trim(r.content_deltas) == trim(r.content), "chunk=%zu: сумма content_delta=%zu != content=%zu",
              cs, r.content_deltas.size(), r.content.size());
    }
}

static void test_long_reasoning(const common_chat_templates_ptr & tmpls) {
    // Архив A10, ход 10:04:18: reasoning_chars_raw=3379 при raw_len=11980.
    std::string reasoning;
    while (reasoning.size() < 3379) {
        reasoning += "Рассуждаю о структуре проекта и следующем шаге правки.\n";
    }
    const std::string content = "Файл обновлён.";
    const std::string raw     = reasoning + "\n</think>\n\n" + content;

    for (size_t cs : { 1, 3, 17 }) {
        auto r = feed_streamed_r867(tmpls, make_inputs_r867("обнови файл", true), raw, cs);
        CHECK(r.reasoning.size() >= 3379, "chunk=%zu: длинные размышления обрезаны: %zu", cs, r.reasoning.size());
        CHECK(trim(r.content) == content, "chunk=%zu: content=%zu байт, ожидалось %zu", cs, r.content.size(),
              content.size());
        CHECK(r.tool_calls.empty(), "chunk=%zu: длинные размышления дали вызов инструмента", cs);
        CHECK(r.shrinks == 0, "chunk=%zu: откат канала на длинных размышлениях (%zu)", cs, r.shrinks);
    }
}

static void test_truncated_turn(const common_chat_templates_ptr & tmpls) {
    // Обрыв по n_predict: блок размышлений не закрыт. Видимого ответа нет, и
    // размышления НЕ должны попасть в content (иначе клиент сохранит их как
    // ответ ассистента - живой дефект R470).
    const std::string reasoning = reasoning_a10();
    const std::string raw       = reasoning;

    for (size_t cs : { 1, 17 }) {
        auto r = feed_streamed_r867(tmpls, make_inputs_r867("обнови файл", true), raw, cs);
        CHECK(trim(r.content).empty(), "chunk=%zu: content=%zu байт при незакрытом блоке размышлений",
              cs, r.content.size());
        CHECK(!r.reasoning.empty(), "chunk=%zu: размышления потеряны при обрыве хода", cs);
        CHECK(trim(r.reasoning) == trim(reasoning), "chunk=%zu: reasoning=%zu байт, ожидалось %zu",
              cs, r.reasoning.size(), reasoning.size());
        CHECK(r.shrinks == 0, "chunk=%zu: откат канала при обрыве (%zu)", cs, r.shrinks);
    }
}

static void test_capabilities_decide_fallback() {
    // Условия включения структурного пути в воркере берутся из возможностей
    // шаблона, а не из его имени. Проверяем оба края:
    //  - шаблон Qwen3.8 вызовы и размышления описывает (проверено в main);
    //  - простой шаблон без tools/think - нет (воркер обязан идти прежним путём).
    const std::string src =
        "{% for m in messages %}<|{{ m.role }}|>{{ m.content }}<|end|>{% endfor %}"
        "{% if add_generation_prompt %}<|assistant|>{% endif %}";
    auto tmpls = common_chat_templates_init(nullptr, src);
    CHECK(tmpls != nullptr, "шаблон без tools не инициализируется");
    if (tmpls == nullptr) {
        return;
    }
    common_json caps = common_chat_templates_get_caps(tmpls.get());
    CHECK(caps.is_object() && caps.contains("supports_tool_calls"), "caps без supports_tool_calls");
    if (caps.is_object() && caps.contains("supports_tool_calls")) {
        CHECK(caps.at("supports_tool_calls").get<bool>() == false,
              "простой шаблон заявлен как поддерживающий вызовы - воркер не откатится");
    }
    common_chat_session session(tmpls.get(), nullptr, make_inputs_r867("привет", false),
                                common_chat_session_params{});
    CHECK(session.thinking_start_tag().empty() && session.thinking_end_tags().empty(),
          "простой шаблон неожиданно описывает блок размышлений");
}

// R867-fix: контракт «PEG-парсер с токен-маркерами НЕЛЬЗЯ кормить одним
// текстом». Это исходная причина живого дефекта Qwen4/Cline: шаблон с
// реальным словарём строит Token(<think>), Token(</think>),
// Token(<tool_call>), а C-мост передавал в common_chat_session только текст
// (generated tokens = NULL). Стартовый <think> приходил из generation_prompt
// токеном, а сгенерированный </think> — текстом и не находился: разбор
// возвращал пустые каналы, после чего R909/R867-восстановление отдавало
// клиенту сырой вывод и получало повторные вызовы инструментов.
//
// Здесь без модели и без большого словаря создаётся ровно тот же контракт:
// фальшивые special-маркеры + фальшивый токенизатор generation_prompt. В
// токен-режиме текстовый feed обязан не разобраться; после очистки specials
// (так делает bridge_chat_parse_session_create) тот же feed обязан разделиться
// на reasoning/content. Связку с C-мостом держит Go-guard
// TestR867BridgeMarkersTextMode, а этот тест фиксирует причину и результат.
struct fake_special_r867 {
    const char * text;
    llama_token id;
};

#if defined(BRIDGE_LLAMA_HAS_CHAT_SPECIALS)
static common_peg_tokens fake_specials_r867() {
    common_peg_tokens out;
    const fake_special_r867 defs[] = {
        {"<think>", 900001},
        {"</think>", 900002},
        {"<tool_call>", 900003},
        {"</tool_call>", 900004},
    };
    for (const auto & d : defs) {
        out.ids[d.text] = d.id;
        out.tokens[d.id] = common_peg_token{d.text, LLAMA_TOKEN_ATTR_CONTROL};
    }
    return out;
}

static common_chat_input tokenize_fake_r867(const std::string & text, const common_peg_tokens & specials) {
    common_chat_input out;
    out.text = text;
    out.tokens.assign(text.size(), LLAMA_TOKEN_NULL);
    for (const auto & kv : specials.tokens) {
        const std::string & piece = kv.second.text;
        if (piece.empty()) {
            continue;
        }
        size_t pos = 0;
        while ((pos = text.find(piece, pos)) != std::string::npos) {
            out.tokens[pos] = kv.first;
            pos += piece.size();
        }
    }
    return out;
}

static bool parse_text_feed_r867(
    const std::string & template_src,
    bool token_mode,
    const std::string & raw,
    std::string & reasoning,
    std::string & content) {
    common_chat_templates_ptr tmpls = common_chat_templates_init(nullptr, template_src);
    if (tmpls == nullptr) {
        return false;
    }
    const common_peg_tokens specials = fake_specials_r867();
    if (token_mode) {
        common_chat_templates_set_specials(tmpls.get(), specials);
    } else {
        // Тот же выбор, что делает C-мост: парсер шаблона остаётся, но его
        // токен-маркеры отключены — разбор идёт литералами.
        common_chat_templates_set_specials(tmpls.get(), common_peg_tokens{});
    }
    common_chat_templates_inputs inputs = make_inputs_r867("обнови файл", true);
    common_chat_params applied = common_chat_templates_apply(tmpls.get(), inputs);
    common_chat_parser_params pp(applied);
    pp.parser = applied.parser;
    pp.generation_prompt = tokenize_fake_r867(applied.generation_prompt, specials);
    try {
        common_chat_msg msg = common_chat_parse(common_chat_input(raw), false, pp);
        reasoning = msg.reasoning_content;
        content = msg.content;
        return true;
    } catch (...) {
        return false;
    }
}

static void test_token_aware_parser_rejects_text_feed(const std::string & template_path) {
    const std::string template_src = read_file(template_path);
    const std::string reasoning = reasoning_a10();
    const std::string content = content_a10();
    const std::string raw = reasoning + "\n</think>\n\n" + content;

    std::string token_reasoning, token_content;
    const bool token_parsed = parse_text_feed_r867(
        template_src, true, raw, token_reasoning, token_content);
    const bool token_split_ok = token_parsed &&
        trim(token_reasoning) == trim(reasoning) &&
        trim(token_content) == trim(content);
    CHECK(!token_split_ok,
          "токен-парсер неожиданно разобрал текстовый feed: проверка текстового контракта моста устарела");

    std::string text_reasoning, text_content;
    const bool text_parsed = parse_text_feed_r867(
        template_src, false, raw, text_reasoning, text_content);
    CHECK(text_parsed, "текстовый режим не смог разобрать stop-ход");
    if (text_parsed) {
        CHECK(trim(text_reasoning) == trim(reasoning),
              "текстовый режим: reasoning=%zu байт, ожидалось %zu",
              text_reasoning.size(), reasoning.size());
        CHECK(trim(text_content) == trim(content),
              "текстовый режим: content=%zu байт, ожидалось %zu",
              text_content.size(), content.size());
    }
}

#endif // BRIDGE_LLAMA_HAS_CHAT_SPECIALS

int main(int argc, char ** argv) {
    const std::string template_path = (argc > 1) ? argv[1] : TEST_CHAT_TEMPLATE_R867;
    std::printf("R867 chat parse test: template=%s\n", template_path.c_str());

    common_chat_templates_ptr tmpls = common_chat_templates_init(nullptr, read_file(template_path));
    if (tmpls == nullptr) {
        std::fprintf(stderr, "FAIL: common_chat_templates_init returned null for %s\n", template_path.c_str());
        return 2;
    }
    common_json caps = common_chat_templates_get_caps(tmpls.get());
    CHECK(caps.is_object() && caps.contains("supports_tool_calls") && caps.at("supports_tool_calls").get<bool>(),
          "шаблон стенда не заявлен как поддерживающий вызовы: %s", caps.dump().c_str());

    test_stop_turn(tmpls);
    test_tool_call_turn(tmpls);
    test_long_reasoning(tmpls);
    test_truncated_turn(tmpls);
    test_capabilities_decide_fallback();
#if defined(BRIDGE_LLAMA_HAS_CHAT_SPECIALS)
    test_token_aware_parser_rejects_text_feed(template_path);
#else
    std::printf("R867 chat parse test: llama.cpp has no chat-specials API; skipping the specials-specific text-feed check\n");
#endif

    if (g_failures != 0) {
        std::printf("R867 chat parse test: FAILED (%d of %d checks)\n", g_failures, g_checks);
        return 1;
    }
    std::printf("R867 chat parse test: OK (%d checks)\n", g_checks);
    return 0;
}
