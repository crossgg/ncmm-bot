package botcore

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	DefaultLogMaxSizeBytes   int64 = 2 * 1024 * 1024 // 单文件内置 2MB 上限防刷屏
	DefaultLogRetentionDays  int   = 7               // 默认保留 7 天
)

// RotatingFileWriter 简单的按大小切分的滚动日志文件写入器（保留兼容）。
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
		maxSize = DefaultLogMaxSizeBytes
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

// ManagedLogger 支持热开关、按天切分、自动清理过期文件与一键清空的统一日志输出器。
// 当 enabled=false 时仅输出至 stdout（零磁盘写入，由宿主内存环形缓冲捕获供面板实时查看）。
type ManagedLogger struct {
	mu            sync.Mutex
	dir           string
	prefix        string
	maxSize       int64
	stdout        io.Writer
	enabled       bool
	retentionDays int
	nowFunc       func() time.Time

	curDate string
	curPath string
	curSize int64
	file    *os.File
}

func NewManagedLogger(dir, prefix string, maxSize int64) *ManagedLogger {
	if maxSize <= 0 {
		maxSize = DefaultLogMaxSizeBytes
	}
	return &ManagedLogger{
		dir:           dir,
		prefix:        strings.TrimSpace(prefix),
		maxSize:       maxSize,
		stdout:        os.Stdout,
		enabled:       false,
		retentionDays: DefaultLogRetentionDays,
		nowFunc:       time.Now,
	}
}

// Apply 动态切换是否写入日志文件及保留天数；关闭时会立即释放文件句柄，不再写盘。
func (m *ManagedLogger) Apply(enabled bool, retentionDays int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if retentionDays <= 0 {
		retentionDays = DefaultLogRetentionDays
	}
	m.enabled = enabled
	m.retentionDays = retentionDays

	if !enabled {
		m.closeFileLocked()
		return
	}
	m.cleanupExpiredLocked(m.nowFunc())
}

// Write 始终输出至 stdout（供宿主内存捕获），仅在 enabled=true 时同步写入按天切分的日志文件。
func (m *ManagedLogger) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.stdout != nil {
		_, _ = m.stdout.Write(p)
	}
	if !m.enabled {
		return len(p), nil
	}

	now := m.nowFunc()
	today := now.Format("2006-01-02")
	if m.file == nil || m.curDate != today {
		m.closeFileLocked()
		m.cleanupExpiredLocked(now)
		if err := m.openDayLocked(today); err != nil {
			// 写盘失败不影响 stdout 正常输出
			return len(p), nil
		}
	}

	writeLen := int64(len(p))
	if m.curSize+writeLen > m.maxSize {
		m.rotateDayLocked(today)
	}
	if m.file != nil {
		n, err := m.file.Write(p)
		if err == nil {
			m.curSize += int64(n)
		}
	}
	return len(p), nil
}

// ClearFiles 释放当前文件句柄并删除插件目录下所有归属本插件的历史 .log / .log.old 文件。
func (m *ManagedLogger) ClearFiles() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.closeFileLocked()
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var lastErr error
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !isOwnedLogFile(name, m.prefix) {
			continue
		}
		full := filepath.Join(m.dir, name)
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			if truncErr := os.Truncate(full, 0); truncErr != nil {
				lastErr = err
			}
		}
	}
	return lastErr
}

// Close 关闭当前打开的日志文件句柄。
func (m *ManagedLogger) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closeFileLocked()
	return nil
}

func (m *ManagedLogger) closeFileLocked() {
	if m.file != nil {
		_ = m.file.Close()
		m.file = nil
	}
	m.curDate = ""
	m.curPath = ""
	m.curSize = 0
}

func (m *ManagedLogger) openDayLocked(dateStr string) error {
	if err := os.MkdirAll(m.dir, 0755); err != nil {
		return err
	}
	filename := fmt.Sprintf("%s-%s.log", m.prefix, dateStr)
	full := filepath.Join(m.dir, filename)
	var size int64
	if info, err := os.Stat(full); err == nil {
		size = info.Size()
	}
	f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	m.file = f
	m.curDate = dateStr
	m.curPath = full
	m.curSize = size
	return nil
}

func (m *ManagedLogger) rotateDayLocked(dateStr string) {
	path := m.curPath
	m.closeFileLocked()
	if path != "" {
		backup := path + ".old"
		_ = os.Remove(backup)
		_ = os.Rename(path, backup)
	}
	_ = m.openDayLocked(dateStr)
}

func (m *ManagedLogger) cleanupExpiredLocked(now time.Time) {
	if m.retentionDays <= 0 {
		return
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	cutoffDate := todayStart.AddDate(0, 0, -(m.retentionDays - 1))

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !isOwnedLogFile(name, m.prefix) {
			continue
		}
		full := filepath.Join(m.dir, name)
		if fileDate, ok := parseDailyLogDate(name, m.prefix, now.Location()); ok {
			if fileDate.Before(cutoffDate) {
				_ = os.Remove(full)
			}
			continue
		}
		// 兼容清理旧版单文件如 qqbot.log / qqbot.log.old（按最后修改时间判断）
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoffDate) {
			_ = os.Remove(full)
		}
	}
}

func isOwnedLogFile(filename, prefix string) bool {
	lower := strings.ToLower(filename)
	p := strings.ToLower(prefix)
	if !strings.HasSuffix(lower, ".log") && !strings.HasSuffix(lower, ".log.old") {
		return false
	}
	if p == "" {
		return true
	}
	return lower == p+".log" ||
		lower == p+".log.old" ||
		strings.HasPrefix(lower, p+"-") ||
		lower == "ncmm-"+p+".log" ||
		lower == "ncmm-"+p+".log.old"
}

func parseDailyLogDate(filename, prefix string, loc *time.Location) (time.Time, bool) {
	lower := strings.ToLower(filename)
	p := strings.ToLower(prefix) + "-"
	if !strings.HasPrefix(lower, p) {
		return time.Time{}, false
	}
	rest := strings.TrimPrefix(lower, p)
	rest = strings.TrimSuffix(rest, ".old")
	rest = strings.TrimSuffix(rest, ".log")
	if len(rest) != 10 {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02", rest, loc)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
