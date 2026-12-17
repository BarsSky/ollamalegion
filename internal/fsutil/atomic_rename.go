// Package fsutil — небольшие файловые помощники, общие для хранилищ состояния.
package fsutil

import (
	"os"
	"runtime"
	"time"
)

// RenameReplace заменяет dst файлом src. На Windows os.Rename поверх
// существующего файла иногда падает с "Access is denied" (антивирус/индексатор
// держит только что созданный файл); для конфигурационных JSON это уже давало
// плавающие красные тесты. Повторяем rename с короткой паузой, а в крайнем
// случае удаляем dst и повторяем — потеря атомарности только в аварийной ветке,
// зато сохранение не падает из-за секундной блокировки.
func RenameReplace(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	lastErr := err
	for i := 0; i < 5; i++ {
		time.Sleep(time.Duration(10*(i+1)) * time.Millisecond)
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		lastErr = err
	}
	if rmErr := os.Remove(dst); rmErr == nil || os.IsNotExist(rmErr) {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}
