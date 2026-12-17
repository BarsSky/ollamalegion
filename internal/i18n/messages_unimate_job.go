package i18n

func init() { Register(messagesUnimateJob) }

// messagesUnimateJob — unimate/job.go: разбор задания и контракт артефактов.
//
// Русские тексты сохранены дословно; клиенты и тесты разбирают коды отказов, а
// текст сообщения — объяснение для оператора.
var messagesUnimateJob = map[string]map[Lang]string{
	"unimate.job.assets_unavailable": {
		RU: "хранилище ригов недоступно",
		EN: "the rig storage is unavailable",
	},
	"unimate.job.prompt_required": {
		RU: "нужен непустой prompt",
		EN: "a non-empty prompt is required",
	},
	"unimate.job.prompt_too_long": {
		RU: "prompt длиннее %d символов",
		EN: "the prompt is longer than %d characters",
	},
	"unimate.job.repetitions_range": {
		RU: "numRepetitions должен быть 1…%d",
		EN: "numRepetitions must be 1…%d",
	},
	"unimate.job.cfg_scale_range": {
		RU: "cfgScale должен быть в диапазоне 1…10",
		EN: "cfgScale must be in the range 1…10",
	},
	"unimate.job.bad_format": {
		RU: "формат %q не поддержан (glb или glb+fbx)",
		EN: "format %q is not supported (glb or glb+fbx)",
	},
	"unimate.job.weights_missing_files": {
		RU: "файлы весов отсутствуют",
		EN: "the weight files are missing",
	},
	"unimate.job.weights_not_installed": {
		RU: "веса модели %s не установлены: %s",
		EN: "the weights of model %s are not installed: %s",
	},
	"unimate.job.weights_hint": {
		RU: "положите чекпойнт в том весов (%s) и повторите задание",
		EN: "put the checkpoint into the weights volume (%s) and repeat the job",
	},
	"unimate.job.asset_required": {
		RU: "нужен assetId",
		EN: "assetId is required",
	},
	"unimate.job.asset_not_found": {
		RU: "актив %s не найден",
		EN: "asset %s was not found",
	},
	"unimate.job.asset_not_preprocessed": {
		RU: "актив %s не размечен (status=%s); выполните POST /api/unimate/assets/%s/preprocess",
		EN: "asset %s is not preprocessed (status=%s); run POST /api/unimate/assets/%s/preprocess",
	},
	"unimate.job.asset_preprocessing": {
		RU: "актив %s сейчас размечается; повторите позже",
		EN: "asset %s is being preprocessed now; retry later",
	},
	"unimate.job.preprocess_hint": {
		RU: "разметьте риг кнопкой «Разметить» или передайте autoPreprocess:true",
		EN: "preprocess the rig with the \"Preprocess\" button or pass autoPreprocess:true",
	},
	"unimate.job.asset_deleted": {
		RU: "актив %s удалён после постановки задания",
		EN: "asset %s was deleted after the job was queued",
	},
	"unimate.job.auto_preprocess_failed": {
		RU: "автоматическая разметка актива не удалась: %s",
		EN: "automatic preprocessing of the asset failed: %s",
	},
	"unimate.job.asset_still_not_preprocessed": {
		RU: "актив не размечен после автоматической разметки",
		EN: "the asset is not preprocessed after automatic preprocessing",
	},
	"unimate.job.asset_changed": {
		RU: "актив %s изменился после постановки задания (status=%s); разместите его заново",
		EN: "asset %s changed after the job was queued (status=%s); preprocess it again",
	},
	"unimate.job.artifacts_dir_failed": {
		RU: "каталог артефактов: %s",
		EN: "artifact directory: %s",
	},
	"unimate.job.bad_artifact_name": {
		RU: "недопустимое имя артефакта",
		EN: "invalid artifact name",
	},
	"unimate.job.artifact_outside_job_dir": {
		RU: "артефакт вне каталога задания",
		EN: "the artifact is outside the job directory",
	},
	"unimate.job.artifact_missing": {
		RU: "артефакт %s не найден на диске",
		EN: "artifact %s was not found on disk",
	},
	"unimate.job.required_artifact_missing": {
		RU: "движок не создал обязательный артефакт формата %s",
		EN: "the engine did not create a required artifact of format %s",
	},
	"unimate.job.png_preview_missing": {
		RU: "движок не создал PNG-превью",
		EN: "the engine did not create a PNG preview",
	},
	"unimate.job.int_required": {
		RU: "%s должен быть целым числом",
		EN: "%s must be an integer",
	},
	"unimate.job.number_required": {
		RU: "%s должен быть числом",
		EN: "%s must be a number",
	},
}
