// chat_parse.cpp - R867 (2026-12-09): структурный разбор ответа llama.cpp.
//
// ЗАЧЕМ. До R867 воркер разбирал ответ модели сам: искал текстовые маркеры
// размышлений (R190/R404/R471/R482/R485), держал вывод до закрывающего маркера,
// а на таймауте запечатывал content. Живой архив A10 (2026-12-09): 33/33 хода с
// final_content_len=0, 8 ходов с content_sealed=true и 2 доставленными байтами
// при 1.1-1.6 КБ накопленного текста, reasoning 3.4 КБ при reasoning_sent=false.
// Причина - граница reasoning/content/tool-calls угадывалась, а не бралась из
// chat-шаблона.
//
// ЧТО ЗДЕСЬ. Обёртка над common_chat_session (c/llama.cpp/common/chat.h):
// шаблон модели через auto-parser строит PEG-парсер (и GBNF для вызовов),
// session.feed()/finish() отдают common_chat_msg с полями content,
// reasoning_content, tool_calls, а common_chat_msg_diff - дельты для стрима.
// Воркер больше не должен искать маркеры: он получает готовые каналы.
//
// Контракт C API (bridge.h):
//   bridge_chat_parse_session_create(...) -> opaque handle | NULL
//   bridge_chat_parse_session_feed(handle, chunk, len, is_final, out_json, size)
//   bridge_chat_parse_session_info(handle, ...) - generation_prompt, grammar,
//       thinking_start, thinking_end_tags, additional_stops, has_template
//   bridge_chat_parse_session_free(handle)
//
// JSON ответа feed (одна строка, без переводов строк):
//   {
//     "content": "...",              // накопленный видимый текст
//     "reasoning_content": "...",    // накопленные размышления
//     "content_delta": "...",        // прирост с прошлого вызова
//     "reasoning_content_delta": "...",
//     "tool_call_delta": {...} | null,
//     "tool_calls": [{id,name,arguments}...],
//     "done": true|false
//   }
// Вызывающий не склеивает content сам: все поля уже накоплены парсером.

#include "bridge.h"
#include "chat.h"
#include "llama.h"

#include <cstring>
#include <memory>
#include <string>
#include <vector>

struct BridgeChatParseSession {
    common_chat_templates_ptr                tmpls;
    std::unique_ptr<common_chat_session>     sess;
    common_chat_msg                          prev;
    // R867-fix (2026-12-09): хвост неполного UTF-8 между вызовами feed.
    //
    // ЖИВОЙ ФАКТ (проверено на фикстурах стенда): если кусок текста заканчивается
    // ПОСРЕДИ многобайтового символа, частичный PEG-разбор на следующем куске
    // переклассифицирует каналы: reasoning 1768 Б -> 0 и content 0 -> 1792, через
    // кусок обратно. compute_diffs на таком развороте отдаёт ПОВТОРНЫЙ прирост,
    // и клиент видит размышления дважды (замер: сумма content_delta=70061 при
    // содержании 2940). С выровненными кусками расхождений нет ни на одном
    // размере (1, 2, 3, 5, 17, 32, 64 байта).
    //
    // Токены llama.cpp режут UTF-8 произвольно, поэтому выравнивание - забота
    // моста: парсеру отдаётся только завершённый текст, хвост ждёт следующий
    // вызов. На finish хвост отдаётся как есть: результат финального разбора
    // авторитетен и разворота уже не будет.
    std::string                              pending_utf8;
    // R867: разбирает ли шаблон структурные вызовы и размышления. Это условие
    // включения структурного пути во воркере: если шаблон вызовы не описывает,
    // прежний текстовый разбор находит их эвристикой, а PEG - нет, и ход потерял
    // бы вызов инструмента.
    bool                                     supports_tool_calls = false;
    bool                                     finished = false;
};

extern "C" {
struct InternalModel;
}

// build_msgs_r867 - C-массив сообщений в common_chat_msg.
//
// Повторяет разбор из chat_thinking.cpp (structured tool history R246): шаблоны
// gemma/Qwen рисуют вызовы и результаты только из этих полей.
static std::vector<common_chat_msg> build_msgs_r867(
    const struct CBridgeChatMessage* messages, int32_t n_messages) {
    std::vector<common_chat_msg> msgs;
    msgs.reserve(static_cast<size_t>(n_messages));
    for (int32_t i = 0; i < n_messages; i++) {
        common_chat_msg m;
        if (messages[i].role != NULL) {
            m.role = messages[i].role;
        }
        if (messages[i].content != NULL) {
            m.content = messages[i].content;
        }
        if (messages[i].tool_call_id != NULL) {
            m.tool_call_id = messages[i].tool_call_id;
        }
        if (messages[i].tool_calls_json != NULL && messages[i].tool_calls_json[0] != '\0') {
            common_json arr = common_json::parse_no_throw(messages[i].tool_calls_json);
            if (arr.is_array()) {
                for (const auto & item : arr) {
                    if (!item.is_object()) {
                        continue;
                    }
                    common_chat_tool_call tc;
                    if (item.contains("id") && item.at("id").is_string()) {
                        tc.id = item.at("id").get<std::string>();
                    }
                    if (item.contains("function") && item.at("function").is_object()) {
                        const common_json & fn = item.at("function");
                        if (fn.contains("name") && fn.at("name").is_string()) {
                            tc.name = fn.at("name").get<std::string>();
                        }
                        if (fn.contains("arguments")) {
                            const common_json & args = fn.at("arguments");
                            if (args.is_string()) {
                                tc.arguments = args.get<std::string>();
                            } else if (!args.is_null()) {
                                tc.arguments = args.dump();
                            }
                        }
                    }
                    if (!tc.name.empty()) {
                        m.tool_calls.push_back(tc);
                    }
                }
            }
        }
        msgs.push_back(std::move(m));
    }
    return msgs;
}

// build_inputs_r867 - messages + tools -> common_chat_templates_inputs.
static common_chat_templates_inputs build_inputs_r867(
    std::vector<common_chat_msg> msgs, const char* tools_json,
    bool enable_thinking, bool add_generation_prompt) {
    common_chat_templates_inputs inputs;
    inputs.messages = std::move(msgs);
    inputs.add_generation_prompt = add_generation_prompt;
    inputs.use_jinja = true;  // нужен для enable_thinking и auto-parser
    inputs.enable_thinking = enable_thinking;
    // AUTO обязателен: при дефолтном NONE auto-parser не извлекает
    // reasoning_content вовсе (build_parser: extract_reasoning = reasoning_format
    // != NONE), и размышления попадают в content - ровно тот живой дефект, ради
    // которого делался R867. AUTO = формат message.reasoning_content (как
    // common_reasoning_format из llama-server по умолчанию).
    inputs.reasoning_format = COMMON_REASONING_FORMAT_AUTO;
    if (tools_json != NULL && tools_json[0] != '\0') {
        try {
            common_json tools_arr = common_json::parse_no_throw(tools_json);
            if (tools_arr.is_array() && !tools_arr.empty()) {
                inputs.tools = common_chat_tools_parse_oaicompat(tools_arr);
            }
        } catch (...) {
            inputs.tools.clear();
        }
    }
    return inputs;
}

// utf8_complete_len_r867 - длина префикса s без незавершённого UTF-8 символа.
//
// Возвращает s.size(), если текст завершён. Хвост длиной до 3 байт (неполный символ)
// удерживается мостом до следующего feed: частичный PEG-разбор на разрезанном
// символе переклассифицирует каналы (см. BridgeChatParseSession::pending_utf8).
static size_t utf8_complete_len_r867(const std::string & s) {
    const size_t n = s.size();
    for (size_t back = 1; back <= 3 && back <= n; back++) {
        const unsigned char c = static_cast<unsigned char>(s[n - back]);
        if (c < 0x80) {
            // ASCII-байт: символ завершён.
            return n;
        }
        if ((c & 0xC0) == 0xC0) {
            // Ведущий байт последовательности: сколько её байт уже пришло.
            size_t need = 0;
            if ((c & 0xE0) == 0xC0) {
                need = 2;
            } else if ((c & 0xF0) == 0xE0) {
                need = 3;
            } else if ((c & 0xF8) == 0xF0) {
                need = 4;
            } else {
                // Некорректный ведущий байт: не задерживаем, пусть решает парсер.
                return n;
            }
            return back < need ? n - back : n;
        }
        // Байт-продолжение: идём дальше назад к ведущему.
    }
    // Более 3 байт продолжений без ведущего - некорректный текст, не задерживаем.
    return n;
}

// copy_out_r867 - скопировать строку в C-буфер, вернуть длину или -4.
static int32_t copy_out_r867(const std::string & s, char* out, int32_t out_size) {
    int32_t len = static_cast<int32_t>(s.size());
    if (out == NULL || out_size <= 0) {
        return len;
    }
    if (len >= out_size) {
        return -4;
    }
    std::memcpy(out, s.c_str(), static_cast<size_t>(len));
    out[len] = '\0';
    return len;
}

// msg_json_r867 - текущее сообщение + дельты от прошлого.
static std::string msg_json_r867(const common_chat_msg & prev, const common_chat_msg & cur, bool done) {
    std::string content_delta;
    std::string reasoning_delta;
    bool have_tool_delta = false;
    common_chat_tool_call tool_delta;

    for (const auto & d : common_chat_msg_diff::compute_diffs(prev, cur)) {
        content_delta += d.content_delta;
        reasoning_delta += d.reasoning_content_delta;
        if (d.tool_call_index != std::string::npos) {
            have_tool_delta = true;
            tool_delta = d.tool_call_delta;
        }
    }

    common_json out = common_json::object();
    out["content"] = cur.content;
    out["reasoning_content"] = cur.reasoning_content;
    out["content_delta"] = content_delta;
    out["reasoning_content_delta"] = reasoning_delta;
    out["done"] = done;

    common_json calls = common_json::array();
    for (const auto & tc : cur.tool_calls) {
        common_json one = common_json::object();
        one["id"] = tc.id;
        one["name"] = tc.name;
        one["arguments"] = tc.arguments;
        calls.push_back(one);
    }
    out["tool_calls"] = calls;

    if (have_tool_delta) {
        common_json td = common_json::object();
        td["id"] = tool_delta.id;
        td["name"] = tool_delta.name;
        td["arguments"] = tool_delta.arguments;
        out["tool_call_delta"] = td;
    } else {
        out["tool_call_delta"] = nullptr;
    }
    return out.dump();
}

extern "C" {

// bridge_chat_parse_session_create - открыть сессию структурного разбора.
//
// Возвращает opaque handle или NULL. out_format - common_chat_format, по нему
// вызывающий понимает, что auto-parser поддерживает (0 = CONTENT_ONLY).
void* bridge_chat_parse_session_create(
    void* model,
    const char* chat_template_override,
    const char* tools_json,
    const struct CBridgeChatMessage* messages,
    int32_t n_messages,
    bool enable_thinking,
    bool add_generation_prompt,
    int32_t* out_format
) {
    if (model == NULL || messages == NULL || n_messages <= 0) {
        return NULL;
    }
    const struct llama_model* lmodel = *(const struct llama_model**)model;
    if (lmodel == NULL) {
        return NULL;
    }

    // Исключение Jinja/анализа шаблона НЕ должно пересекать extern "C": для
    // шаблона, который llama.cpp не разобрал (анализ не удался), apply бросает
    // std::invalid_argument. Выход из C++-исключения через C-границу - это
    // std::terminate всего cppworker. Поэтому любой сбой = NULL, и воркер идёт
    // прежним текстовым путём (см. requestParseR867).
    try {
        std::string tmpl_override = (chat_template_override != NULL) ? std::string(chat_template_override) : std::string();
        common_chat_templates_ptr tmpls = common_chat_templates_init(lmodel, tmpl_override, "", "");
        if (tmpls == nullptr) {
            return NULL;
        }

        // R867-fix: мост кормит парсер ТОЛЬКО текстом, без token_id (см.
        // ChatParseSession.Feed -> common_chat_input(text)). Шаблонный
        // auto-parser с vocab строит маркеры размышлений/вызовов как
        // Token(<think>), Token(</think>), Token(<tool_call>), а у текстового
        // потока все tokens = LLAMA_TOKEN_NULL: маркеры не находятся. Qwen3.8
        // отдавал видимый ответ в reasoning («только размышления»), Qwen4
        // получал пустой разбор -> R909-восстановление и цикл вызовов. Очищаем
        // реестр special для ЭТОГО parse-only шаблона: p.token(...) откатывается
        // к literal и находит те же маркеры в тексте. Рендер промпта не затронут.
#if defined(BRIDGE_LLAMA_HAS_CHAT_SPECIALS)
        common_chat_templates_set_specials(tmpls.get(), common_peg_tokens{});
#else
        // llama.cpp v1.0.0 has no common_chat_templates_set_specials /
        // common_peg_tokens yet. The old pin keeps its legacy token-aware
        // parser; this workaround is only available on the newer pin.
#endif

        auto h = std::make_unique<BridgeChatParseSession>();
        h->tmpls = std::move(tmpls);
        common_chat_templates_inputs inputs = build_inputs_r867(
            build_msgs_r867(messages, n_messages), tools_json, enable_thinking, add_generation_prompt);

        h->sess = std::make_unique<common_chat_session>(
            h->tmpls.get(), llama_model_get_vocab(lmodel), inputs, common_chat_session_params{});
        h->prev = common_chat_msg();
        common_json caps = common_chat_templates_get_caps(h->tmpls.get());
        if (caps.is_object() && caps.contains("supports_tool_calls") &&
            caps.at("supports_tool_calls").is_boolean()) {
            h->supports_tool_calls = caps.at("supports_tool_calls").get<bool>();
        }
        if (out_format != NULL) {
            *out_format = static_cast<int32_t>(h->sess->format());
        }
        return h.release();
    } catch (const std::exception & e) {
        return NULL;
    } catch (...) {
        return NULL;
    }
}

// bridge_chat_parse_session_info - метаданные сессии для воркера/сэмплера.
// Любой буфер может быть NULL (тогда только длина в возврате).
int32_t bridge_chat_parse_session_info(
    void* handle,
    char* out_generation_prompt,
    int32_t gp_size,
    char* out_grammar,
    int32_t grammar_size,
    char* out_thinking_start,
    int32_t ts_size,
    char* out_thinking_ends_json,
    int32_t te_size,
    bool* out_has_template,
    bool* out_supports_tool_calls,
    bool* out_reasoning_modeled
) {
    auto * h = static_cast<BridgeChatParseSession*>(handle);
    if (h == NULL || !h->sess) {
        return -1;
    }
    if (out_has_template != NULL) {
        *out_has_template = h->sess->has_template();
    }
    if (out_supports_tool_calls != NULL) {
        *out_supports_tool_calls = h->supports_tool_calls;
    }
    if (out_reasoning_modeled != NULL) {
        // Шаблон описывает блок размышлений (маркер открытия/закрытия): только
        // тогда auto-parser вообще извлекает reasoning_content.
        *out_reasoning_modeled = !h->sess->thinking_start_tag().empty() ||
                                 !h->sess->thinking_end_tags().empty();
    }
    int32_t r = copy_out_r867(h->sess->generation_prompt(), out_generation_prompt, gp_size);
    if (r == -4) {
        return -4;
    }
    r = copy_out_r867(h->sess->grammar(), out_grammar, grammar_size);
    if (r == -4) {
        return -4;
    }
    r = copy_out_r867(h->sess->thinking_start_tag(), out_thinking_start, ts_size);
    if (r == -4) {
        return -4;
    }
    common_json ends = common_json::array();
    for (const auto & e : h->sess->thinking_end_tags()) {
        ends.push_back(e);
    }
    return copy_out_r867(ends.dump(), out_thinking_ends_json, te_size);
}

// bridge_chat_parse_session_feed - скормить очередной кусок текста.
//
// is_final=true - конец хода: вызывает finish() и помечает сессию завершённой.
// out_json - JSON из msg_json_r867 (см. шапку файла). Возвращает длину,
// -1 неверные аргументы, -4 буфер мал, -5 сессия уже завершена.
int32_t bridge_chat_parse_session_feed(
    void* handle,
    const char* chunk,
    int32_t chunk_len,
    bool is_final,
    char* out_json,
    int32_t out_size
) {
    auto * h = static_cast<BridgeChatParseSession*>(handle);
    if (h == NULL || !h->sess) {
        return -1;
    }
    if (h->finished) {
        return -5;
    }
    std::string text = h->pending_utf8;
    if (chunk != NULL && chunk_len > 0) {
        text.append(chunk, static_cast<size_t>(chunk_len));
    }
    // См. pending_utf8: парсеру отдаём только завершённый UTF-8. На finish
    // отдаём всё, включая возможный неполный хвост.
    const size_t usable = is_final ? text.size() : utf8_complete_len_r867(text);
    h->pending_utf8 = text.substr(usable);
    text.resize(usable);
    try {
        common_chat_input in(text);
        const common_chat_msg & cur = is_final ? h->sess->finish(in) : h->sess->feed(in);
        std::string json = msg_json_r867(h->prev, cur, is_final);
        h->prev = cur;
        if (is_final) {
            h->finished = true;
        }
        return copy_out_r867(json, out_json, out_size);
    } catch (...) {
        // Тот же довод, что в create: исключение не должно пересекать C-границу.
        // -1 для Go-обёртки = ошибка разбора; воркер финализирует последним
        // удачным состоянием и не дублирует уже отданные дельты.
        return -1;
    }
}

// bridge_chat_parse_session_free - освободить сессию.
void bridge_chat_parse_session_free(void* handle) {
    delete static_cast<BridgeChatParseSession*>(handle);
}

} // extern "C"
