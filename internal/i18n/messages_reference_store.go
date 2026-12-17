package i18n

func init() { Register(messagesReferenceStore) }

// messagesReferenceStore — reference/store.go: чтение и запись файла
// model-reference.json.
//
// Русские тексты сохранены дословно: по ним оператор отличает «файла нет» от
// «файл битый/неизвестной версии».
var messagesReferenceStore = map[string]map[Lang]string{
	"reference.store.read_failed": {
		RU: "reference: не удалось прочитать файл хранилища — работаем без данных",
		EN: "reference: failed to read the store file — running without data",
	},
	"reference.store.parse_failed": {
		RU: "reference: файл хранилища не разобран — работаем без данных",
		EN: "reference: the store file could not be parsed — running without data",
	},
	"reference.store.unknown_version": {
		RU: "reference: неизвестная версия файла хранилища — работаем без данных",
		EN: "reference: unknown store file version — running without data",
	},
	"reference.store.loaded": {
		RU: "reference: файл хранилища загружен",
		EN: "reference: the store file was loaded",
	},
	"reference.store.repaired_memory_only": {
		RU: "reference: починенные params шаблонов остались только в памяти",
		EN: "reference: the repaired template params remained in memory only",
	},
	"reference.store.params_repaired": {
		RU: "reference: params шаблонов починены (массив → объект)",
		EN: "reference: template params were repaired (array → object)",
	},
	"reference.store.seed_templates_memory_only": {
		RU: "reference: seed-шаблоны добавлены только в память",
		EN: "reference: seed templates were added to memory only",
	},
	"reference.store.seed_templates_added": {
		RU: "reference: недостающие seed-шаблоны добавлены",
		EN: "reference: the missing seed templates were added",
	},
	"reference.store.seed_not_written": {
		RU: "reference: сид из доков не записан на диск",
		EN: "reference: the seed from the docs was not written to disk",
	},
	"reference.store.seeded": {
		RU: "reference: однократный сид из docs/operations/model-tuning-reference.ru.md выполнен",
		EN: "reference: the one-time seed from docs/operations/model-tuning-reference.ru.md was completed",
	},
	"reference.store.persist_failed": {
		RU: "reference: запись файла хранилища не удалась — изменение только в памяти",
		EN: "reference: writing the store file failed — the change is in memory only",
	},
	"reference.store.persist_warning": {
		RU: "изменение сохранено в памяти, но файл %s записать не удалось: %s",
		EN: "the change was saved in memory, but the file %s could not be written: %s",
	},
}
