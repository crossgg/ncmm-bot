package botcore

import (
	"os"
	"path/filepath"
	"sync"
)

// RotatingFileWriter 简单的按大小切分的滚动日志文件写入器。
type RotatingFileWriter struct {
	mu       sync.Mutex
	filename string
	maxSize  int64
	maxFiles int
	file     *os.File
	curSize  int64
}

func NewRotatingFileWriter(filename string, maxSize int64, maxFiles int) (*RotatingFileWriter, error) {
	if maxSize <= 0 {
		maxSize = 5 * 1024 * 1024 // 默认 5MB
	}
	if maxFiles <= 0 {
		maxFiles = 1
	}

	w := &RotatingFileWriter{
		filename: filename,
		maxSize:  maxSize,
		maxFiles: maxFiles,
	}
	if err := w.openExistingOrNew(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingFileWriter) openExistingOrNew() error {
	if err := os.MkdirAll(filepath.Dir(w.filename), 0755); err != nil {
		return err
	}
	info, err := os.Stat(w.filename)
	if err == nil {
		w.curSize = info.Size()
	} else {
		w.curSize = 0
	}

	f, err := os.OpenFile(w.filename, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	w.file = f
	return nil
}

func (w *RotatingFileWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		if err := w.openExistingOrNew(); err != nil {
			return 0, err
		}
	}

	writeLen := int64(len(p))
	if w.curSize+writeLen > w.maxSize {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}

	n, err = w.file.Write(p)
	w.curSize += int64(n)
	return n, err
}

func (w *RotatingFileWriter) rotate() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}

	backupName := w.filename + ".old"
	_ = os.Remove(backupName)
	_ = os.Rename(w.filename, backupName)

	w.curSize = 0
	return w.openExistingOrNew()
}

func (w *RotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		return err
	}
	return nil
}
