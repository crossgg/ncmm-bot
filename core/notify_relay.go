package botcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// NotifyHistory 记录本地 /notify 接口最近接收并转发的通知历史。
type NotifyHistory struct {
	Time    string `json:"time"`
	Title   string `json:"title"`
	Content string `json:"content"`
	Level   string `json:"level,omitempty"`
	Status  string `json:"status"`
}

// NotifyRelay 处理来自 ncmm 宿主的 /notify Webhook 推送，并广播给所有已绑定管理员。
type NotifyRelay struct {
	adapter BotAdapter
	store   ConfigStore

	mu      sync.Mutex
	history []NotifyHistory
}

func NewNotifyRelay(adapter BotAdapter, store ConfigStore) *NotifyRelay {
	return &NotifyRelay{
		adapter: adapter,
		store:   store,
		history: make([]NotifyHistory, 0, 50),
	}
}

// History 返回最近 50 条推送历史的副本。
func (r *NotifyRelay) History() []NotifyHistory {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]NotifyHistory, len(r.history))
	copy(out, r.history)
	return out
}

func (r *NotifyRelay) RecordHistory(title, content, level, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item := NotifyHistory{
		Time:    time.Now().Format("15:04:05"),
		Title:   title,
		Content: content,
		Level:   level,
		Status:  status,
	}
	if len(r.history) >= 50 {
		r.history = r.history[1:]
	}
	r.history = append(r.history, item)
}

// HandleHTTP 作为 HTTP Handler 挂载在各插件的 POST /notify 路由上。
func (r *NotifyRelay) HandleHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(req.Body, 512*1024))
	if err != nil {
		http.Error(w, "Read body failed", http.StatusBadRequest)
		return
	}
	defer req.Body.Close()

	var payload NotifyPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		payload.Content = string(body)
	}
	NormalizeNotifyPayload(&payload, string(body))

	cfg := r.store.GetHostConfig()
	admins := ParseAdminIDs(cfg.AdminIDs)
	if len(admins) == 0 {
		log.Printf("[%s-Notify] 收到推送通知但未配置管理员 %s，已跳过: %s", r.adapter.PlatformName(), r.adapter.IDLabel(), payload.Title)
		r.RecordHistory(payload.Title, payload.Content, payload.Level, "未配置管理员")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"skipped","reason":"no admin configured"}`))
		return
	}

	if err := r.SendToAdmins(req.Context(), payload); err != nil {
		log.Printf("[%s-Notify] 推送消息给管理员失败: %v", r.adapter.PlatformName(), err)
		r.RecordHistory(payload.Title, payload.Content, payload.Level, "推送失败: "+err.Error())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "error": err.Error()})
		return
	}

	log.Printf("[%s-Notify] 成功推送通知至 %d 位管理员: %s", r.adapter.PlatformName(), len(admins), payload.Title)
	r.RecordHistory(payload.Title, payload.Content, payload.Level, "推送成功")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// SendToAdmins 将通知广播发送给所有已配置管理员，至少成功一位或汇总全部错误。
func (r *NotifyRelay) SendToAdmins(ctx context.Context, payload NotifyPayload) error {
	cfg := r.store.GetHostConfig()
	admins := ParseAdminIDs(cfg.AdminIDs)
	if len(admins) == 0 {
		return fmt.Errorf("尚未绑定管理员 %s", r.adapter.IDLabel())
	}
	var errs []string
	for _, adminID := range admins {
		sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := r.adapter.SendNotify(sendCtx, adminID, payload)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", adminID, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// NormalizeNotifyPayload 补齐标题、正文、级别与时间默认值。
func NormalizeNotifyPayload(p *NotifyPayload, rawFallback string) {
	if strings.TrimSpace(p.Title) == "" {
		p.Title = "NCMM 任务推送"
	}
	if strings.TrimSpace(p.Content) == "" {
		switch {
		case strings.TrimSpace(p.Msg) != "":
			p.Content = p.Msg
		case strings.TrimSpace(p.Text) != "":
			p.Content = p.Text
		default:
			p.Content = strings.TrimSpace(rawFallback)
		}
	}
	if strings.TrimSpace(p.Time) == "" {
		p.Time = time.Now().Format("2006-01-02 15:04:05")
	}
	if strings.TrimSpace(p.Level) == "" {
		lowerTitle := strings.ToLower(p.Title)
		switch {
		case strings.Contains(lowerTitle, "失败") || strings.Contains(lowerTitle, "异常") || strings.Contains(lowerTitle, "error"):
			p.Level = "error"
		case strings.Contains(lowerTitle, "警告") || strings.Contains(lowerTitle, "跳过") || strings.Contains(lowerTitle, "warn"):
			p.Level = "warn"
		case strings.Contains(lowerTitle, "成功") || strings.Contains(lowerTitle, "完成"):
			p.Level = "success"
		default:
			p.Level = "info"
		}
	}
}

// FormatNotifyText 生成通用的纯文本通知格式（供 QQ 等纯文本渠道使用）。
func FormatNotifyText(p NotifyPayload) string {
	NormalizeNotifyPayload(&p, "")
	icon := "📢"
	switch strings.ToLower(strings.TrimSpace(p.Level)) {
	case "error":
		icon = "⚠️"
	case "warn":
		icon = "🔔"
	case "success":
		icon = "✅"
	}
	return fmt.Sprintf("%s【%s】\n时间: %s\n------------------------\n%s",
		icon, p.Title, p.Time, p.Content)
}
