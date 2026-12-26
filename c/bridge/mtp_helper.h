// mtp_helper.h — R1142: изолированный C++ helper MTP-контекстом.
//
// Пока helper создаёт только draft/MTP-контекст и объект common_speculative.
// Генерация и verification подключаются следующим этапом; поэтому MTP-гейт
// в operatorLoad всё ещё закрыт. C-мост получает opaque handle и не зависит
// от C++ типов llama.cpp.
#ifndef OLLAMALEGION_MTP_HELPER_H
#define OLLAMALEGION_MTP_HELPER_H

#ifdef __cplusplus
extern "C" {
#endif

struct bridge_mtp_handle;

// Создать MTP draft-контекст для target model/context и инициализировать
// common_speculative. model/ctx_tgt — непрозрачные llama_model*/llama_context*.
// При ошибке возвращает NULL и заполняет *error_msg (malloc, caller free).
// max_draft <= 0 → 3.
struct bridge_mtp_handle* bridge_mtp_create(
    void* model,
    void* ctx_tgt,
    int max_draft,
    char** error_msg
);

void bridge_mtp_destroy(struct bridge_mtp_handle* handle);

#ifdef __cplusplus
}
#endif

#endif // OLLAMALEGION_MTP_HELPER_H
