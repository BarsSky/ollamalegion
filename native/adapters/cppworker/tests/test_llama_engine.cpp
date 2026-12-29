#include "llama_engine.hpp"

#include <algorithm>
#include <atomic>
#include <cmath>
#include <memory>
#include <cstdint>
#include <cstdlib>
#include <fstream>
#include <iostream>
#include <stdexcept>
#include <string>
#include <vector>

namespace {

using ol::adapters::cppworker::LlamaBatchedDecodeResult;
using ol::adapters::cppworker::LlamaBatchedGenerationRequest;
using ol::adapters::cppworker::LlamaBatchedGenerationResult;
using ol::adapters::cppworker::LlamaBatchedSequence;
using ol::adapters::cppworker::LlamaChatMessage;
using ol::adapters::cppworker::LlamaChatPromptResult;
using ol::adapters::cppworker::LlamaEngine;
using ol::adapters::cppworker::LlamaEmbeddingResult;
using ol::adapters::cppworker::LlamaEngineConfig;
using ol::adapters::cppworker::LlamaGenerationOptions;
using ol::adapters::cppworker::LlamaGenerationResult;
using ol::adapters::cppworker::LlamaStopReason;
using ol::adapters::cppworker::LlamaTokenizeOptions;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

LlamaEngineConfig test_config(const std::string& model_path) {
    LlamaEngineConfig config;
    config.model_path = model_path;
    config.n_gpu_layers = 0;
    config.n_ctx = 256;
    config.n_batch = 16;
    config.n_ubatch = 8;
    config.n_seq_max = 1;
    config.n_threads = 1;
    config.n_threads_batch = 1;
    return config;
}

std::string joined(const std::vector<std::int32_t>& tokens) {
    std::string result;
    for (std::int32_t token : tokens) {
        if (!result.empty()) {
            result += ",";
        }
        result += std::to_string(token);
    }
    return result;
}

void test_missing_and_invalid_models(const std::string& model_path) {
    {
        LlamaEngine engine(test_config(model_path + ".does-not-exist"));
        std::string error;
        check(!engine.load(error), "missing model should fail to load");
        check(!error.empty(), "missing model should report an error");
        check(!engine.is_loaded(), "missing model must leave the engine unloaded");
    }

    {
        LlamaEngine engine(test_config(""));
        std::string error;
        check(!engine.load(error), "empty model path should fail");
        check(error.find("model_path") != std::string::npos,
              "empty model path error should name model_path");
    }

    const std::string invalid_path = model_path + ".invalid";
    {
        std::ofstream invalid(invalid_path, std::ios::binary | std::ios::trunc);
        invalid << "this is not a GGUF file\n";
    }
    {
        LlamaEngine engine(test_config(invalid_path));
        std::string error;
        check(!engine.load(error), "invalid model should fail to load");
        check(error.find("failed to load model") != std::string::npos,
              "invalid model error should report the model load failure");
        check(!engine.is_loaded(), "invalid model must leave the engine unloaded");
    }
    std::remove(invalid_path.c_str());
}

void test_invalid_context_configuration(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.n_batch = 0;
    LlamaEngine engine(config);
    std::string error;
    check(!engine.load(error), "zero n_batch should be rejected");
    check(error.find("n_batch") != std::string::npos,
          "zero n_batch error should name n_batch");
    check(!engine.is_loaded(), "invalid configuration must leave the engine unloaded");
}

void test_context_creation_failure(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    // 256 context cells divided by 1000 sequences rounds to zero, which
    // llama.cpp rejects during llama_init_from_model().
    config.n_seq_max = 1000;
    LlamaEngine engine(config);
    std::string error;
    const bool loaded = engine.load(error);
    check(!loaded, "context creation should fail with too many sequences");
    check(error.find("failed to create llama context") != std::string::npos,
          "context creation error should be reported, got: " + error);
    check(!engine.is_loaded(),
          "context creation failure must leave the engine unloaded");
}

void test_eog_stop(const std::string& eos_model_path) {
    LlamaEngine engine(test_config(eos_model_path));
    std::string error;
    const bool loaded = engine.load(error);
    check(loaded, "EOG fixture failed to load: " + error);

    LlamaGenerationOptions options;
    options.max_tokens = 4;
    const LlamaGenerationResult generated = engine.generate("", options);
    check(generated.ok, "EOG generation failed: " + generated.error);
    check(generated.stop_reason == LlamaStopReason::eos,
          "token 0 configured as EOS should stop generation with eos");
    check(generated.prompt_token_count == 1 && generated.prompt_tokens[0] == 29,
          "empty prompt with add_special should tokenize to BOS only");
    check(generated.generated_token_count == 0 &&
              generated.generated_tokens.empty() && generated.text.empty(),
          "EOG stop should not emit the EOS token");
}

void test_prompt_chunking(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.n_batch = 2;
    config.n_ubatch = 1;
    LlamaEngine engine(config);
    std::string error;
    const bool loaded = engine.load(error);
    check(loaded, "load for chunking test failed: " + error);

    LlamaGenerationOptions options;
    options.max_tokens = 3;
    const LlamaGenerationResult generated = engine.generate("aaaa", options);
    check(generated.ok, "chunked generation failed: " + generated.error);
    check(generated.prompt_token_count == 5,
          "prompt 'aaaa' should tokenize to BOS plus four tokens");
    check(generated.text == "aaa" && generated.generated_token_count == 3,
          "chunked generation should produce three tokens of 'a'");
    check(generated.stop_reason == LlamaStopReason::max_tokens,
          "chunked generation should stop at max_tokens");
}

void test_load_tokenize_generate_unload(const std::string& model_path) {
    LlamaEngine engine(test_config(model_path));
    std::string error;
    const bool loaded = engine.load(error);
    check(loaded, "tiny model failed to load: " + error);
    check(engine.is_loaded(), "engine should report loaded after load()");

    const auto metadata = engine.metadata();
    check(metadata.n_vocab == 35, "expected tiny model vocabulary of 35 tokens");
    check(metadata.n_ctx_train == 256, "expected tiny model train context 256");
    check(metadata.n_embd == 32, "expected tiny model embedding width 32");
    check(metadata.n_layer == 1, "expected tiny model layer count 1");
    check(metadata.n_ctx == 256, "expected configured context 256");
    check(metadata.n_batch == 16, "expected configured batch 16");
    check(metadata.n_ubatch == 8, "expected configured ubatch 8");
    check(metadata.n_seq_max == 1, "expected one sequence");
    check(!metadata.model_description.empty(), "model description should be set");

    {
        std::string already_loaded_error;
        check(!engine.load(already_loaded_error),
              "load() on an already loaded engine should be rejected");
        check(already_loaded_error.find("already loaded") != std::string::npos,
              "already-loaded error should be explicit");
        check(engine.is_loaded(), "rejected load() must not unload the engine");
    }

    std::vector<std::int32_t> tokens;
    bool tokenized = engine.tokenize("a", tokens, error,
                                     LlamaTokenizeOptions{false, false});
    check(tokenized, "tokenize('a') failed: " + error);
    check(tokens.size() == 1 && tokens[0] == 0,
          "tokenize('a') should produce token 0, got [" + joined(tokens) + "]");

    tokenized = engine.tokenize("a", tokens, error,
                                LlamaTokenizeOptions{true, false});
    check(tokenized, "tokenize('a', add_special) failed: " + error);
    check(tokens.size() == 2 && tokens[0] == 29 && tokens[1] == 0,
          "tokenize('a', add_special) should produce [29,0], got [" +
              joined(tokens) + "]");

    tokenized = engine.tokenize("ab", tokens, error,
                                LlamaTokenizeOptions{false, false});
    check(tokenized, "tokenize('ab') failed: " + error);
    check(tokens.size() == 2 && tokens[0] == 0 && tokens[1] == 1,
          "tokenize('ab') should produce [0,1], got [" + joined(tokens) + "]");

    LlamaGenerationOptions options;
    options.max_tokens = 6;
    const LlamaGenerationResult generated = engine.generate("a", options);
    check(generated.ok, "generation failed: " + generated.error);
    check(generated.stop_reason == LlamaStopReason::max_tokens,
          "generation should stop at max_tokens");
    check(generated.text == "aaaaaa",
          "zero-logit tiny model should greedily generate 'aaaaaa', got '" +
              generated.text + "'");
    check(generated.generated_tokens.size() == 6,
          "generation should return six generated tokens");
    check(std::all_of(generated.generated_tokens.begin(),
                      generated.generated_tokens.end(),
                      [](std::int32_t token) { return token == 0; }),
          "all generated tokens should be token 0");
    check(generated.prompt_token_count == 2,
          "prompt should contain BOS plus token 0");
    check(generated.prompt_tokens.size() == 2 && generated.prompt_tokens[0] == 29 &&
              generated.prompt_tokens[1] == 0,
          "prompt tokens should be [29,0]");
    check(generated.generated_token_count == 6,
          "generated token count should be 6");

    const LlamaGenerationResult repeated = engine.generate("a", options);
    check(repeated.ok, "repeated generation failed: " + repeated.error);
    check(repeated.text == generated.text,
          "repeated generation should be deterministic");
    check(repeated.generated_tokens == generated.generated_tokens,
          "repeated generation tokens should be identical");

    LlamaGenerationOptions no_tokens;
    no_tokens.max_tokens = 0;
    const LlamaGenerationResult empty = engine.generate("a", no_tokens);
    check(empty.ok, "zero-token generation should be accepted");
    check(empty.stop_reason == LlamaStopReason::max_tokens,
          "zero-token generation should stop at max_tokens");
    check(empty.generated_tokens.empty() && empty.text.empty(),
          "zero-token generation should produce no tokens/text");

    LlamaGenerationOptions many_tokens;
    many_tokens.max_tokens = 1000;
    const LlamaGenerationResult limited = engine.generate("a", many_tokens);
    check(limited.ok, "context-limited generation failed: " + limited.error);
    check(limited.stop_reason == LlamaStopReason::context_limit,
          "generation should stop at context capacity");
    check(limited.generated_token_count == 254,
          "256-token context with a 2-token prompt should allow 254 tokens, got " +
              std::to_string(limited.generated_token_count));

    engine.unload();
    check(!engine.is_loaded(), "engine should report unloaded after unload()");
    check(engine.metadata().n_vocab == 0,
          "metadata should be cleared after unload()");

    const bool reloaded = engine.load(error);
    check(reloaded, "engine should reload cleanly: " + error);
    check(engine.is_loaded(), "engine should be loaded after reload");
    const LlamaGenerationResult after_reload = engine.generate("a", options);
    check(after_reload.ok && after_reload.text == generated.text,
          "reloaded engine should generate identically");
    engine.unload();
}

void test_token_callback(const std::string& model_path,
                         const std::string& eos_model_path) {
    LlamaEngine engine(test_config(model_path));
    std::string error;
    check(engine.load(error), "callback test failed to load: " + error);

    LlamaGenerationOptions options;
    options.max_tokens = 6;
    std::string concatenated;
    std::size_t callbacks = 0;
    const LlamaGenerationResult streamed =
        engine.generate("a", options, [&](std::string_view piece) {
            concatenated.append(piece);
            ++callbacks;
        });
    check(streamed.ok, "callback generation failed: " + streamed.error);
    check(streamed.text == "aaaaaa",
          "callback generation must still accumulate the full result");
    check(concatenated == streamed.text,
          "callback pieces must concatenate to the non-stream text");
    check(callbacks == 6,
          "callback must see exactly the six generated non-EOG tokens");

    bool callback_ran = false;
    const LlamaGenerationResult failed =
        engine.generate("a", options, [&](std::string_view) {
            callback_ran = true;
            throw std::runtime_error("callback stop");
        });
    check(callback_ran, "failing callback was never invoked");
    check(!failed.ok, "a throwing token callback must fail generation");
    check(failed.error.find("callback") != std::string::npos,
          "callback failure must be reported honestly");
    check(failed.generated_token_count == 1,
          "callback failure should stop after the first emitted token");

    const LlamaGenerationResult after_failure = engine.generate("a", options);
    check(after_failure.ok && after_failure.text == "aaaaaa",
          "engine must remain usable after a callback failure");

    LlamaEngine eos_engine(test_config(eos_model_path));
    check(eos_engine.load(error), "callback EOS model failed to load: " + error);
    std::size_t eos_callbacks = 0;
    const LlamaGenerationResult eos_generation =
        eos_engine.generate("", options, [&](std::string_view) {
            ++eos_callbacks;
        });
    check(eos_generation.ok &&
              eos_generation.stop_reason == LlamaStopReason::eos,
          "callback EOS generation should stop with eos");
    check(eos_callbacks == 0 && eos_generation.text.empty(),
          "EOG must not emit a token callback");
}

void test_embeddings(const std::string& model_path) {
    LlamaEngineConfig config;
    config.model_path = model_path;
    config.n_ctx = 256;
    config.n_batch = 16;
    config.n_ubatch = 8;
    config.n_threads = 1;
    config.n_threads_batch = 1;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "embedding fixture failed to load: " + error);
    const LlamaEmbeddingResult result = engine.embed("a");
    check(result.ok && result.embedding.size() == 32 &&
              result.token_count > 0,
          "embedding must return n_embd floats and token count");
    for (const float value : result.embedding) {
        check(std::isfinite(value), "embedding values must be finite");
    }
    LlamaGenerationOptions options;
    options.max_tokens = 2;
    const LlamaGenerationResult generated = engine.generate("a", options);
    check(generated.ok && generated.text == "aa",
          "generation must still work after embedding mode");
}

void test_sampling_options(const std::string& model_path) {
    LlamaEngineConfig config;
    config.model_path = model_path;
    config.n_ctx = 256;
    config.n_batch = 16;
    config.n_ubatch = 8;
    config.n_threads = 1;
    config.n_threads_batch = 1;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "sampling fixture failed to load: " + error);

    LlamaGenerationOptions options;
    options.max_tokens = 3;
    options.temperature = 0.8;
    options.top_k = 1;
    options.top_p = 0.9;
    options.seed = 42;
    const LlamaGenerationResult sampled = engine.generate("a", options);
    check(sampled.ok && sampled.text == "aaa",
          "top_k=1 sampling should deterministically select token 0");
}

void test_special_token_filter_in_generation(
    const std::string& special_model_path) {
    LlamaEngineConfig config;
    config.model_path = special_model_path;
    config.n_ctx = 256;
    config.n_batch = 16;
    config.n_ubatch = 8;
    config.n_threads = 1;
    config.n_threads_batch = 1;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "special-token fixture failed to load: " + error);

    LlamaGenerationOptions options;
    options.max_tokens = 3;
    options.parse_special = true;
    std::string streamed;
    // Token 0 is the control token <SPECIAL_30>; prompt "b" is token 1 and
    // keeps tokenization valid (the fixture no longer contains "a").
    const LlamaGenerationResult result =
        engine.generate("b", options, [&](std::string_view piece) {
            streamed.append(piece);
        });
    check(result.ok && result.text.empty() && streamed.empty(),
          "R1126 special-token filter must drop unreferenced generated control token");
    check(result.generated_token_count > 0,
          "filtered special tokens must still count as generated tokens");
}

void test_stop_strings(const std::string& model_path) {
    LlamaEngine engine(test_config(model_path));
    std::string error;
    check(engine.load(error), "stop-string test failed to load: " + error);
    LlamaGenerationOptions options;
    options.max_tokens = 4;
    options.stop_strings = {"a"};
    const LlamaGenerationResult stopped = engine.generate("a", options);
    check(stopped.ok && stopped.stop_reason == LlamaStopReason::eos,
          "an exact stop-string token must stop as eos");
    check(stopped.text.empty() && stopped.generated_token_count == 1,
          "a stop token must not be emitted but is counted as generated");

    options.stop_strings = {"b"};
    const LlamaGenerationResult normal = engine.generate("a", options);
    check(normal.ok && normal.text == "aaaa" &&
              normal.stop_reason == LlamaStopReason::max_tokens,
          "a non-matching stop string must not affect generation");

    options.stop_strings = {"aa"};
    std::string streamed;
    const LlamaGenerationResult streamed_stop =
        engine.generate("a", options, [&](std::string_view piece) {
            streamed.append(piece);
        });
    check(streamed_stop.ok && streamed_stop.text.empty() &&
              streamed.empty(),
          "a multi-token stop must not leak through the stream callback");
    check(streamed_stop.stop_reason == LlamaStopReason::eos &&
              streamed_stop.generated_token_count == 2,
          "a multi-token stop must stop after the matching tokens");

    options.max_tokens = 1;
    options.stop_strings = {"aa"};
    std::string truncated_stream;
    const LlamaGenerationResult truncated =
        engine.generate("a", options, [&](std::string_view piece) {
            truncated_stream.append(piece);
        });
    check(truncated.ok && truncated.text.empty() &&
              truncated_stream.empty(),
          "a trailing partial stop marker must not leak at max_tokens");
    check(truncated.stop_reason == LlamaStopReason::max_tokens,
          "a partial stop marker must not turn max_tokens into an eos stop");
}

}  // namespace

void test_load_timeout(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.load_timeout_ms = 1;
    config.check_tensors = true;
    LlamaEngine engine(config);
    std::string error;
    const bool loaded = engine.load(error);
    check(!loaded, "load timeout must fail");
    check(error.find("timed out") != std::string::npos,
          "load timeout error should mention timed out, got: " + error);
    check(!engine.is_loaded(), "timed-out load must leave the engine unloaded");
}

void test_chat_template_override(const std::string& model_path) {
    LlamaEngine engine(test_config(model_path));
    std::string error;
    check(engine.load(error), "chat-template fixture failed to load: " + error);
    LlamaChatMessage message;
    message.role = "user";
    message.content = "a";
    LlamaChatPromptResult formatted = engine.format_chat(
        {message}, true, true, {}, 0, "", false, "",
        R"({% for m in messages %}{{ m['role'] }}: {{ m['content'] }}{% endfor %}{% if add_generation_prompt %} assistant: {% endif %})");
    check(formatted.ok && formatted.used_template,
          "explicit chat template must be used: " + formatted.error);
    check(formatted.prompt.find("user: a") != std::string::npos &&
              formatted.prompt.find("assistant:") != std::string::npos,
          "explicit chat template output must include role/content and prefix");
}

void test_fallback_thinking_soft_prompt(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.n_ctx = 1024;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "fallback-thinking fixture failed to load: " +
                                  error);
    LlamaChatMessage message;
    message.role = "user";
    message.content =
        "Please explain the calculation carefully and show your work.";
    LlamaChatPromptResult enabled = engine.format_chat(
        {message}, true, true, {}, 0, "", false, "", "");
    check(enabled.ok && !enabled.used_template &&
              enabled.prompt.find("Before answering, think step by step.") !=
                  std::string::npos,
          "fallback enable_thinking must inject the Go soft-thinking prompt");
    LlamaChatPromptResult disabled = engine.format_chat(
        {message}, true, false, {}, 0, "", false, "", "");
    check(disabled.ok &&
              disabled.prompt.find("Before answering, think step by step.") ==
                  std::string::npos,
          "fallback without thinking must not inject the soft prompt");
    message.content =
        "Пожалуйста, подробно объясни задачу и покажи ход решения.";
    LlamaChatPromptResult russian = engine.format_chat(
        {message}, true, true, {}, 0, "", false, "", "");
    check(russian.ok &&
              russian.prompt.find("Перед ответом подумай пошагово.") !=
                  std::string::npos,
          "fallback soft prompt must follow the conversation language");
}

void test_prefix_cache_reuse(const std::string& model_path) {
    LlamaEngine engine(test_config(model_path));
    std::string error;
    check(engine.load(error), "prefix-cache fixture failed to load: " + error);
    LlamaGenerationOptions options;
    options.max_tokens = 1;
    const LlamaGenerationResult first = engine.generate("a", options);
    check(first.ok, "prefix-cache first generate");
    const LlamaGenerationResult second = engine.generate("a", options);
    check(second.ok, "prefix-cache second generate");
    check(second.prompt_tokens_reused > 0,
          "repeated prompt must reuse the resident KV prefix");
    check(second.text == first.text,
          "prefix reuse must not change deterministic generation");
}

void test_shared_model_contexts(const std::string& model_path) {
    const LlamaEngineConfig config = test_config(model_path);
    LlamaEngine first(config);
    LlamaEngine second(config);
    std::string error;
    check(first.load(error), "shared-model first load: " + error);
    check(second.load(error), "shared-model second load: " + error);
    LlamaGenerationOptions options;
    options.max_tokens = 1;
    const LlamaGenerationResult first_result = first.generate("a", options);
    const LlamaGenerationResult second_result = second.generate("a", options);
    check(first_result.ok && second_result.ok,
          "both shared-model contexts must generate");
    check(first_result.text == second_result.text,
          "shared model must not change deterministic generation");
    first.unload();
    const LlamaGenerationResult after_unload = second.generate("a", options);
    check(after_unload.ok,
          "second context must remain usable after first context unloads");
}

void test_batched_decode(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.n_seq_max = 2;
    config.n_batch = 32;
    config.n_ubatch = 16;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "batched-decode fixture failed to load: " + error);
    std::vector<std::int32_t> first_tokens;
    std::vector<std::int32_t> second_tokens;
    check(engine.tokenize("a", first_tokens, error),
          "batched-decode tokenize a: " + error);
    check(engine.tokenize("b", second_tokens, error),
          "batched-decode tokenize b: " + error);
    check(!first_tokens.empty() && !second_tokens.empty(),
          "batched-decode fixtures must tokenize to non-empty prompts");
    const std::uint32_t n_vocab = engine.metadata().n_vocab;
    LlamaBatchedSequence first;
    first.seq_id = 0;
    first.tokens = first_tokens;
    first.start_pos = 0;
    LlamaBatchedSequence second;
    second.seq_id = 1;
    second.tokens = second_tokens;
    second.start_pos = 0;
    const LlamaBatchedDecodeResult result =
        engine.decode_batch({first, second});
    check(result.ok, "batched decode must succeed: " + result.error);
    check(result.logits.size() == 2,
          "batched decode must return one logits row per sequence");
    check(result.logits[0].size() == n_vocab &&
              result.logits[1].size() == n_vocab,
          "batched decode rows must contain n_vocab logits");
    check(engine.clear_sequence(0),
          "clearing the first batched sequence must succeed");
    LlamaBatchedSequence continuation;
    continuation.seq_id = 1;
    continuation.tokens = {second_tokens.front()};
    continuation.start_pos = static_cast<std::int32_t>(second_tokens.size());
    const LlamaBatchedDecodeResult next =
        engine.decode_batch({continuation});
    check(next.ok,
          "remaining batched sequence must survive clearing its peer: " +
              next.error);
}

void test_batched_generation(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.n_seq_max = 2;
    config.n_batch = 64;
    config.n_ubatch = 16;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "batched-generation fixture failed to load: " +
                                 error);
    std::vector<std::int32_t> first_tokens;
    std::vector<std::int32_t> second_tokens;
    check(engine.tokenize("a", first_tokens, error),
          "batched-generation tokenize a: " + error);
    check(engine.tokenize("b", second_tokens, error),
          "batched-generation tokenize b: " + error);
    std::vector<LlamaBatchedGenerationRequest> requests(2);
    requests[0].tokens = first_tokens;
    requests[0].max_tokens = 3;
    requests[1].tokens = second_tokens;
    requests[1].max_tokens = 3;
    const LlamaBatchedGenerationResult result =
        engine.generate_batch(requests);
    check(result.ok, "batched generation must succeed: " + result.error);
    check(result.tokens.size() == 2,
          "batched generation must return one token list per request");
    check(result.tokens[0].size() == 3 && result.tokens[1].size() == 3,
          "batched generation must respect max_tokens per request");
    for (const auto& generated : result.tokens) {
        for (const std::int32_t token : generated) {
            check(token == 0,
                  "zero-logit tiny model must greedily select token 0");
        }
    }
}

void test_batched_decode_all(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.n_seq_max = 2;
    config.n_batch = 32;
    config.n_ubatch = 16;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "batched-decode-all fixture failed to load: " +
                                 error);
    std::vector<std::int32_t> first_tokens;
    std::vector<std::int32_t> second_tokens;
    check(engine.tokenize("a", first_tokens, error),
          "batched-decode-all tokenize a: " + error);
    check(engine.tokenize("b", second_tokens, error),
          "batched-decode-all tokenize b: " + error);
    LlamaBatchedSequence first;
    first.seq_id = 0;
    first.tokens = first_tokens;
    first.start_pos = 0;
    LlamaBatchedSequence second;
    second.seq_id = 1;
    second.tokens = second_tokens;
    second.start_pos = 0;
    const auto result = engine.decode_batch_all({first, second});
    check(result.ok, "batched decode-all must succeed: " + result.error);
    const std::size_t expected =
        first_tokens.size() + second_tokens.size();
    check(result.logits.size() == expected,
          "batched decode-all must return one logits row per batch token");
    for (const auto& row : result.logits) {
        check(row.size() == engine.metadata().n_vocab,
              "each decode-all row must carry n_vocab logits");
    }
}

void test_mtp_per_seq_optional() {
    const char* mtp_model = std::getenv("CPPWORKER_TEST_MTP_MODEL");
    if (mtp_model == nullptr || mtp_model[0] == '\0') return;
    LlamaEngineConfig config;
    config.model_path = mtp_model;
    config.n_gpu_layers = 0;
    config.n_ctx = 256;
    config.n_batch = 64;
    config.n_ubatch = 32;
    config.n_seq_max = 2;
    config.n_threads = 8;
    config.n_threads_batch = 8;
    config.mtp_enabled = true;
    config.mtp_auto = false;
    config.mtp_max_draft = 2;
    LlamaEngine engine(config);
    std::string error;
    check(engine.load(error), "optional MTP fixture failed to load: " + error);
    check(engine.mtp_batch_available(),
          "optional MTP fixture must expose per-seq MTP primitives");
    std::vector<std::int32_t> first_tokens;
    std::vector<std::int32_t> second_tokens;
    check(engine.tokenize("a", first_tokens, error),
          "optional MTP tokenize a: " + error);
    check(engine.tokenize("b", second_tokens, error),
          "optional MTP tokenize b: " + error);
    LlamaBatchedSequence first;
    first.seq_id = 0;
    first.tokens = first_tokens;
    first.start_pos = 0;
    LlamaBatchedSequence second;
    second.seq_id = 1;
    second.tokens = second_tokens;
    second.start_pos = 0;
    const auto decoded = engine.decode_batch_all({first, second});
    check(decoded.ok, "optional MTP prompt decode failed: " + decoded.error);
    std::vector<std::int32_t> batch_tokens;
    std::vector<std::int32_t> batch_seqs;
    std::vector<std::int32_t> batch_positions;
    for (std::size_t i = 0; i < first_tokens.size(); ++i) {
        batch_tokens.push_back(first_tokens[i]);
        batch_seqs.push_back(0);
        batch_positions.push_back(static_cast<std::int32_t>(i));
    }
    for (std::size_t i = 0; i < second_tokens.size(); ++i) {
        batch_tokens.push_back(second_tokens[i]);
        batch_seqs.push_back(1);
        batch_positions.push_back(static_cast<std::int32_t>(i));
    }
    check(engine.mtp_seq_process_batch(batch_tokens, batch_seqs,
                                       batch_positions) == 0,
          "optional MTP prompt process failed");
    check(engine.mtp_seq_begin(0, first_tokens) == 0,
          "optional MTP begin seq 0 failed");
    check(engine.mtp_seq_begin(1, second_tokens) == 0,
          "optional MTP begin seq 1 failed");
    check(engine.mtp_seq_checkpoint_save(
              0, static_cast<std::int64_t>(first_tokens.size())) == 0,
          "optional MTP checkpoint seq 0 failed");
    check(engine.mtp_seq_checkpoint_save(
              1, static_cast<std::int64_t>(second_tokens.size())) == 0,
          "optional MTP checkpoint seq 1 failed");
    std::vector<std::int32_t> first_draft;
    std::vector<std::int32_t> second_draft;
    check(engine.mtp_seq_draft(
              0, static_cast<int>(first_tokens.size()), first_tokens.back(), 2,
              first_draft) >= 0,
          "optional MTP draft seq 0 failed");
    check(engine.mtp_seq_draft(
              1, static_cast<int>(second_tokens.size()), second_tokens.back(), 2,
              second_draft) >= 0,
          "optional MTP draft seq 1 failed");
    check(engine.mtp_seq_checkpoint_restore_draft(0) == 0,
          "optional MTP draft restore seq 0 failed");
    check(engine.mtp_seq_checkpoint_restore_draft(1) == 0,
          "optional MTP draft restore seq 1 failed");
    check(engine.mtp_seq_checkpoint_restore_tgt(0) == 0,
          "optional MTP target restore seq 0 failed");
    check(engine.mtp_seq_checkpoint_restore_tgt(1) == 0,
          "optional MTP target restore seq 1 failed");
    check(engine.mtp_seq_reset(0) == 0 && engine.mtp_seq_reset(1) == 0,
          "optional MTP reset failed");
    std::vector<LlamaBatchedGenerationRequest> requests(2);
    requests[0].tokens = first_tokens;
    requests[0].max_tokens = 4;
    requests[1].tokens = second_tokens;
    requests[1].max_tokens = 4;
    const LlamaBatchedGenerationResult generated =
        engine.generate_batch(requests);
    check(generated.ok,
          "optional MTP batched generation failed: " + generated.error);
    check(!generated.tokens[0].empty() && !generated.tokens[1].empty(),
          "optional MTP batched generation must produce tokens");
    check(generated.tokens[0].size() <= 4 &&
              generated.tokens[1].size() <= 4,
          "optional MTP batched generation must respect max_tokens");
    check(engine.mtp_stats().requests >= 2,
          "optional MTP batched generation must update MTP stats");
}

void test_load_cancelled(const std::string& model_path) {
    LlamaEngineConfig config = test_config(model_path);
    config.load_cancel = std::make_shared<std::atomic<bool>>(true);
    LlamaEngine engine(config);
    std::string error;
    check(!engine.load(error), "pre-cancelled load must fail");
    check(error.find("cancelled") != std::string::npos,
          "load cancellation error should mention cancelled, got: " + error);
    check(!engine.is_loaded(), "cancelled load must leave engine unloaded");
}

int main(int argc, char** argv) {
    if (argc != 4) {
        std::cerr << "usage: " << (argc > 0 ? argv[0] : "test")
                  << " <tiny-gguf-path> <tiny-eos-gguf-path> "
                     "<tiny-special-gguf-path>\n";
        return 2;
    }

    const std::string model_path = argv[1];
    const std::string eos_model_path = argv[2];
    const std::string special_model_path = argv[3];
    test_missing_and_invalid_models(model_path);
    test_invalid_context_configuration(model_path);
    test_context_creation_failure(model_path);
    test_eog_stop(eos_model_path);
    test_prompt_chunking(model_path);
    test_load_tokenize_generate_unload(model_path);
    test_token_callback(model_path, eos_model_path);
    test_stop_strings(model_path);
    test_embeddings(model_path);
    test_sampling_options(model_path);
    test_special_token_filter_in_generation(special_model_path);
    test_chat_template_override(model_path);
    test_fallback_thinking_soft_prompt(model_path);
    test_prefix_cache_reuse(model_path);
    test_shared_model_contexts(model_path);
    test_batched_decode(model_path);
    test_batched_generation(model_path);
    test_batched_decode_all(model_path);
    test_mtp_per_seq_optional();
    test_load_cancelled(model_path);
    test_load_timeout(model_path);
    std::cout << "llama engine tests passed\n";
    return 0;
}
