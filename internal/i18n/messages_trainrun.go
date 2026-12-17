package i18n

// messages_trainrun.go — сообщения пакета internal/trainrun (R820/R821/R846):
// обучение, разбор датасетов, загрузка датасетов с Hugging Face, свой движок
// из манифеста.
//
// ПРАВИЛА ТЕ ЖЕ, что в messages.go: RU — исходная формулировка без правки
// смысла (тесты trainrun сверяют подстроки, операторские инструкции ссылаются
// на текст), EN — перевод с сохранением технических терминов (dataset, base,
// HF repo id, engine, argv, jsonl, parquet), набор fmt-глаголов в RU и EN
// обязан совпадать (TestCatalogVerbParity).
//
// ОСОБЕННОСТЬ %w. В каталоге его нет: i18n.T подставляет аргументы через
// fmt.Sprintf, а %w понимает только fmt.Errorf. Текст берётся из каталога без
// глагола ошибки, обёртка остаётся в коде:
//
//	fmt.Errorf("%s: %w", i18n.T("ключ", ...), err)
//
// Иначе errors.Is/errors.As перестают разворачивать цепочку.
func init() { Register(messagesTrainrun) }

var messagesTrainrun = map[string]map[Lang]string{
	// === internal/trainrun/custom_engine.go: план своего движка =========
	"trainrun.custom_engine.script_not_found": {
		RU: "скрипт движка %q не найден: %s",
		EN: "engine script %q not found: %s",
	},
	"trainrun.custom_engine.engine_failed": {
		RU: "движок %q",
		EN: "engine %q",
	},
	"trainrun.custom_engine.command_script_not_found": {
		RU: "движок %q: скрипт из команды не найден: %s",
		EN: "engine %q: script from the command not found: %s",
	},
	"trainrun.custom_engine.dataset_required": {
		RU: "движок %q требует dataset: укажите файл из каталога датасетов",
		EN: "engine %q requires dataset: specify a file from the datasets directory",
	},
	"trainrun.custom_engine.dataset_format_mismatch": {
		RU: "датасет %q имеет формат %q, а движок %q принимает %s",
		EN: "dataset %q has format %q, but engine %q accepts %s",
	},
	"trainrun.custom_engine.base_required": {
		RU: "движок %q требует base: укажите каталог базы или HF repo id",
		EN: "engine %q requires base: specify a base directory or an HF repo id",
	},
	"trainrun.custom_engine.param_missing": {
		RU: "параметр %q не задан, а значения по умолчанию нет",
		EN: "parameter %q is not set and there is no default value",
	},
	"trainrun.custom_engine.param_expected_int": {
		RU: "параметр %q: ожидалось целое число, получено %v",
		EN: "parameter %q: expected an integer, got %v",
	},
	"trainrun.custom_engine.param_out_of_range": {
		RU: "параметр %q=%v вне диапазона",
		EN: "parameter %q=%v is out of range",
	},
	"trainrun.custom_engine.param_expected_number": {
		RU: "параметр %q: ожидалось число, получено %v",
		EN: "parameter %q: expected a number, got %v",
	},
	"trainrun.custom_engine.param_expected_bool_string": {
		RU: "параметр %q: ожидалось true/false, получено %q",
		EN: "parameter %q: expected true/false, got %q",
	},
	"trainrun.custom_engine.param_expected_bool_value": {
		RU: "параметр %q: ожидалось true/false, получено %v",
		EN: "parameter %q: expected true/false, got %v",
	},
	"trainrun.custom_engine.param_not_allowed": {
		RU: "параметр %q=%q: допустимо %s",
		EN: "parameter %q=%q: allowed values are %s",
	},
	"trainrun.custom_engine.param_expected_string": {
		RU: "параметр %q: ожидалась строка, получено %v",
		EN: "parameter %q: expected a string, got %v",
	},
	"trainrun.custom_engine.base_tilde_unsupported": {
		RU: "база %q: сокращение ~ не раскрывается, укажите путь внутри %s",
		EN: "base %q: ~ expansion is not supported, specify a path inside %s",
	},
	"trainrun.custom_engine.base_outside_models": {
		RU: "база %q вне каталога моделей (%s): путь наружу не разрешён",
		EN: "base %q is outside the models directory (%s): paths outside are not allowed",
	},
	"trainrun.custom_engine.base_dir_not_found": {
		RU: "каталог базы %q не найден в %s",
		EN: "base directory %q was not found in %s",
	},
	"trainrun.custom_engine.python_packages_missing": {
		RU: "нет python-пакетов движка (%s): %v",
		EN: "engine python packages are missing (%s): %v",
	},

	// === internal/trainrun/custom_engine.go: сохранение и удаление ======
	"trainrun.custom_engine.engines_dir_not_configured_env": {
		RU: "каталог своих движков не настроен (TRAINER_ENGINES_DIR)",
		EN: "custom engines directory is not configured (TRAINER_ENGINES_DIR)",
	},
	"trainrun.custom_engine.manifest_invalid": {
		RU: "манифест невалиден:\n  - %s",
		EN: "manifest is invalid:\n  - %s",
	},
	"trainrun.custom_engine.manifest_script_not_found": {
		RU: "скрипт %q не найден в каталоге движка %s: положите его рядом с %s",
		EN: "script %q was not found in the engine directory %s: put it next to %s",
	},
	"trainrun.custom_engine.engine_dir_failed": {
		RU: "каталог движка",
		EN: "engine directory",
	},
	"trainrun.custom_engine.manifest_write_failed": {
		RU: "запись манифеста",
		EN: "writing the manifest",
	},
	"trainrun.custom_engine.manifest_rename_failed": {
		RU: "переименование манифеста",
		EN: "renaming the manifest",
	},
	"trainrun.custom_engine.id_invalid": {
		RU: "id %q недопустим",
		EN: "id %q is invalid",
	},
	"trainrun.custom_engine.engines_dir_not_configured": {
		RU: "каталог своих движков не настроен",
		EN: "custom engines directory is not configured",
	},
	"trainrun.custom_engine.custom_engine_not_found": {
		RU: "свой движок %q не найден: %v",
		EN: "custom engine %q was not found: %v",
	},

	// === internal/trainrun/hf_datasets.go: поиск и листинг ==============
	"trainrun.hf_datasets.empty_query": {
		RU: "пустой запрос: укажите тему, например «russian instructions» или «medical qa»",
		EN: "empty query: specify a topic, for example \"russian instructions\" or \"medical qa\"",
	},
	"trainrun.hf_datasets.search_response_parse_failed": {
		RU: "ответ хаба не разобран: %v",
		EN: "the hub response could not be parsed: %v",
	},
	"trainrun.hf_datasets.repo_required": {
		RU: "не указан репозиторий",
		EN: "repository is not specified",
	},
	"trainrun.hf_datasets.repo_name_invalid": {
		RU: "имя репозитория %q не похоже на «owner/name»",
		EN: "repository name %q does not look like \"owner/name\"",
	},
	"trainrun.hf_datasets.repo_meta_parse_failed": {
		RU: "описание репозитория не разобрано: %v",
		EN: "the repository description could not be parsed: %v",
	},

	// === internal/trainrun/hf_datasets.go: загрузка файла ===============
	"trainrun.hf_datasets.file_required": {
		RU: "не указан файл внутри репозитория",
		EN: "file inside the repository is not specified",
	},
	"trainrun.hf_datasets.file_path_invalid": {
		RU: "недопустимый путь файла %q",
		EN: "invalid file path %q",
	},
	"trainrun.hf_datasets.file_ext_unsupported": {
		RU: "файл %q: поддерживаются .jsonl, .json и .parquet (CSV конвертируйте заранее)",
		EN: "file %q: .jsonl, .json and .parquet are supported (convert CSV beforehand)",
	},
	"trainrun.hf_datasets.auth_token_required": {
		RU: "хаб требует токен (приватный или лимитированный репозиторий): задайте TRAINER_HF_TOKEN",
		EN: "the hub requires a token (private or gated repository): set TRAINER_HF_TOKEN",
	},
	"trainrun.hf_datasets.hub_status_on_url": {
		RU: "хаб ответил %d на %s",
		EN: "the hub responded %d for %s",
	},
	"trainrun.hf_datasets.file_name_outside": {
		RU: "имя файла %q выходит за каталог датасетов",
		EN: "file name %q escapes the datasets directory",
	},
	"trainrun.hf_datasets.file_too_large": {
		RU: "файл больше %s: скачайте его на том вручную",
		EN: "file is larger than %s: download it manually on the host",
	},
	"trainrun.hf_datasets.empty_file": {
		RU: "хаб отдал пустой файл",
		EN: "the hub returned an empty file",
	},
	"trainrun.hf_datasets.converter_no_jsonl": {
		RU: "конвертер не создал jsonl: %v",
		EN: "the converter did not create jsonl: %v",
	},
	"trainrun.hf_datasets.hub_status": {
		RU: "хаб ответил %d: %s",
		EN: "the hub responded %d: %s",
	},
	"trainrun.hf_datasets.hub_timeout": {
		RU: "хаб не ответил вовремя (%v): проверьте сеть контейнера тренера и TRAINER_HF_URL",
		EN: "the hub did not respond in time (%v): check the trainer container network and TRAINER_HF_URL",
	},
	"trainrun.hf_datasets.hub_dns_failed": {
		RU: "DNS хаба не разрешается из контейнера тренера: задайте TRAINER_HF_URL с доступным зеркалом",
		EN: "the hub DNS cannot be resolved from the trainer container: set TRAINER_HF_URL to an accessible mirror",
	},

	// === internal/trainrun/trainrun.go: разбор тела запроса =============
	"trainrun.trainrun.method_unsupported": {
		RU: "метод %q не поддержан: настоящий прогон реализует sft (dpo — фаза A5 плана)",
		EN: "method %q is not supported: the real run implements sft (dpo is phase A5 of the plan)",
	},
	"trainrun.trainrun.dataset_required": {
		RU: "dataset не задан: укажите имя файла из каталога датасетов или путь к .jsonl",
		EN: "dataset is not set: specify a file name from the datasets directory or a path to a .jsonl file",
	},
	"trainrun.trainrun.base_required": {
		RU: "base не задан, а база по умолчанию не сконфигурирована (TRAINER_BASE_MODEL): укажите поле base",
		EN: "base is not set and no default base model is configured (TRAINER_BASE_MODEL): specify the base field",
	},
	"trainrun.trainrun.lr_out_of_range": {
		RU: "lr=%v вне диапазона (0, 1]: проверьте значение",
		EN: "lr=%v is out of range (0, 1]: check the value",
	},

	// === internal/trainrun/trainrun.go: продолжение с чекпоинта =========
	"trainrun.trainrun.resume_from_not_id": {
		RU: "resumeFrom=%q: ожидается id задания, а не путь",
		EN: "resumeFrom=%q: a job id is expected, not a path",
	},
	"trainrun.trainrun.resume_adapter_missing": {
		RU: "resumeFrom=%q: в %s нет adapter/adapter_config.json — продолжать нечем",
		EN: "resumeFrom=%q: there is no adapter/adapter_config.json in %s — nothing to resume from",
	},
	"trainrun.trainrun.resume_checkpoint_missing": {
		RU: "resumeFrom=%q: в %s нет checkpoint.json с шагом — неизвестно, откуда продолжать",
		EN: "resumeFrom=%q: there is no checkpoint.json with a step in %s — the resume point is unknown",
	},
	"trainrun.trainrun.resume_finished": {
		RU: "resumeFrom=%q: пройдено %d шагов из %d — продолжать нечего (увеличьте steps)",
		EN: "resumeFrom=%q: %d steps of %d are already done — nothing to resume (increase steps)",
	},

	// === internal/trainrun/trainrun.go: датасет и запуск ================
	"trainrun.trainrun.dataset_outside": {
		RU: "датасет %q вне каталога датасетов (%s): путь наружу не разрешён",
		EN: "dataset %q is outside the datasets directory (%s): paths outside are not allowed",
	},
	"trainrun.trainrun.dataset_hint_dir_empty": {
		RU: "каталог пуст",
		EN: "the directory is empty",
	},
	"trainrun.trainrun.dataset_hint_available": {
		RU: "доступны: %s",
		EN: "available: %s",
	},
	"trainrun.trainrun.dataset_not_found": {
		RU: "датасет %q не найден в %s (%s)",
		EN: "dataset %q was not found in %s (%s)",
	},
	"trainrun.trainrun.empty_argv": {
		RU: "пустой argv",
		EN: "empty argv",
	},
	"trainrun.trainrun.run_dir_failed": {
		RU: "каталог прогона",
		EN: "run directory",
	},
	"trainrun.trainrun.manifest_copy_failed": {
		RU: "копия манифеста движка",
		EN: "engine manifest copy",
	},
	"trainrun.trainrun.run_log_failed": {
		RU: "лог прогона",
		EN: "run log",
	},
	"trainrun.trainrun.progress_file_failed": {
		RU: "файл прогресса",
		EN: "progress file",
	},
	"trainrun.trainrun.run_output_read_failed": {
		RU: "чтение вывода прогона",
		EN: "reading the run output",
	},
	"trainrun.trainrun.run_failed_with_tail": {
		RU: "прогон завершился ошибкой (%v); хвост %s:\n%s",
		EN: "the run failed (%v); tail of %s:\n%s",
	},
	"trainrun.trainrun.run_json_missing": {
		RU: "прогон не оставил run.json в %s",
		EN: "the run did not leave run.json in %s",
	},
	"trainrun.trainrun.log_tail_unavailable": {
		RU: "(лог недоступен: %s)",
		EN: "(log is unavailable: %s)",
	},

	// === internal/trainrun/datasets.go: формат одного примера ===========
	"trainrun.datasets.not_json": {
		RU: "не JSON: %v",
		EN: "not JSON: %v",
	},
	"trainrun.datasets.messages_empty": {
		RU: "messages без содержания (все content пустые)",
		EN: "messages has no content (all content values are empty)",
	},
	"trainrun.datasets.preference_empty": {
		RU: "preference: пустой chosen или rejected",
		EN: "preference: chosen or rejected is empty",
	},
	"trainrun.datasets.pairs_empty": {
		RU: "pairs: пустой anchor или positive",
		EN: "pairs: anchor or positive is empty",
	},
	"trainrun.datasets.classified_empty": {
		RU: "classified: пустой text",
		EN: "classified: text is empty",
	},
	"trainrun.datasets.prompt_empty": {
		RU: "prompt пустой",
		EN: "prompt is empty",
	},
	"trainrun.datasets.response_empty": {
		RU: "response пустой (пример без ответа не учит ничему)",
		EN: "response is empty (an example without an answer teaches nothing)",
	},
	"trainrun.datasets.text_empty": {
		RU: "text пустой",
		EN: "text is empty",
	},
	"trainrun.datasets.alpaca_empty": {
		RU: "alpaca: пустой instruction или output",
		EN: "alpaca: instruction or output is empty",
	},
	"trainrun.datasets.sharegpt_no_assistant": {
		RU: "sharegpt: нет ни одной реплики ассистента",
		EN: "sharegpt: there is not a single assistant turn",
	},
	"trainrun.datasets.dialogue_too_short": {
		RU: "dialogue: меньше двух непустых реплик",
		EN: "dialogue: fewer than two non-empty turns",
	},
	"trainrun.datasets.unknown_format": {
		RU: "нет ни messages, ни prompt+response, ни text, ни instruction/conversations/dialogue",
		EN: "none of messages, prompt+response, text, instruction/conversations/dialogue is present",
	},
}
