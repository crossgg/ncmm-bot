package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	botcore "github.com/crossgg/ncmm-bot/core"
	"github.com/crossgg/ncmm-bot/feishu/bot"
)

type ConfigManager interface {
	Get() ConfigDTO
	Save(*ConfigDTO) error
}

type ConfigDTO struct {
	AutoNotify         *bool  `json:"auto_notify"`
	Domain             string `json:"domain"`
	AppID              string `json:"app_id"`
	AppSecret          string `json:"app_secret"`
	AdminOpenID        string `json:"admin_open_id"`
	ExecTimeoutMinutes int    `json:"exec_timeout_minutes"`
	LogEnabled         *bool  `json:"log_enabled,omitempty"`
	LogRetentionDays   int    `json:"log_retention_days,omitempty"`
	Port               int    `json:"port"`
	Host               string `json:"host"`
	NCMMHome           string `json:"ncmm_home"`
	NCMMExe            string `json:"ncmm_exe"`
}

type GatewayStatusGetter interface {
	GetStatus() (bot.Status, string)
	Restart(ctx context.Context)
	ClearLogs() error
}

type Server struct {
	cm     ConfigManager
	botCli *bot.Client
	gw     GatewayStatusGetter
	relay  *botcore.NotifyRelay
	srv    *http.Server
}

func NewServer(cm ConfigManager, botCli *bot.Client, gw GatewayStatusGetter, relay *botcore.NotifyRelay) *Server {
	return &Server{
		cm:     cm,
		botCli: botCli,
		gw:     gw,
		relay:  relay,
	}
}

func (s *Server) Start(ctx context.Context) error {
	cfg := s.cm.Get()
	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/notify", s.relay.HandleHTTP)
	mux.HandleFunc("/api/status", s.handleAPIStatus)
	mux.HandleFunc("/api/config", s.handleAPIConfig)
	mux.HandleFunc("/api/test_token", s.handleAPITestToken)
	mux.HandleFunc("/api/test_notify", s.handleAPITestNotify)
	mux.HandleFunc("/api/clear_logs", s.handleAPIClearLogs)

	s.srv = &http.Server{
		Addr:    addr,
		Handler: mux,
	}

	log.Printf("[Feishu-Web] 正在启动 Web 控制台与 Notify 监听服务: http://%s", addr)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(shutdownCtx)
	}()

	if err := s.srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("HTTP 服务异常退出: %w", err)
	}
	return nil
}

func (s *Server) handleAPIStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cm.Get()
	status, lastErr := s.gw.GetStatus()
	hist := s.relay.History()

	resp := map[string]any{
		"config":       cfg,
		"status":       status,
		"last_error":   lastErr,
		"notify_count": len(hist),
		"history":      hist,
		"has_admin":    len(botcore.ParseAdminIDs(cfg.AdminOpenID)) > 0,
		"has_auth":     cfg.AppID != "" && cfg.AppSecret != "",
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleAPIConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ConfigDTO
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Port <= 0 {
		req.Port = 5608
	}
	if req.ExecTimeoutMinutes <= 0 {
		req.ExecTimeoutMinutes = 60
	}
	if req.Host == "" {
		req.Host = "127.0.0.1"
	}
	if req.Domain == "" {
		req.Domain = bot.DomainFeishu
	}
	if req.AutoNotify == nil {
		defTrue := true
		req.AutoNotify = &defTrue
	}
	if err := s.cm.Save(&req); err != nil {
		http.Error(w, "保存配置失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.botCli.UpdateConfig(req.AppID, req.AppSecret, req.Domain)
	s.gw.Restart(context.Background())

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"message": "配置已成功保存并生效！",
	})
}

func (s *Server) handleAPITestToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		AppID     string `json:"app_id"`
		AppSecret string `json:"app_secret"`
		Domain    string `json:"domain"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	testCli := s.botCli
	if req.AppID != "" && req.AppSecret != "" {
		testCli = bot.NewClient(req.AppID, req.AppSecret, req.Domain)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := testCli.TestCredentials(ctx)

	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"message": "飞书应用凭证校验通过，可以正常连接开放平台！",
	})
}

func (s *Server) handleAPITestNotify(w http.ResponseWriter, r *http.Request) {
	err := s.relay.SendToAdmins(r.Context(), botcore.NotifyPayload{
		Title:   "NCMM 测试通知",
		Content: "这是一条来自飞书机器人控制台的测试卡片推送消息。机器人通知链路工作完全正常！",
		Level:   "success",
		Time:    time.Now().Format("2006-01-02 15:04:05"),
	})
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": err.Error()})
		return
	}
	s.relay.RecordHistory("NCMM 测试通知", "控制台测试卡片推送", "success", "推送成功")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"message": "测试卡片已成功推送到管理员飞书私聊！",
	})
}

func (s *Server) handleAPIClearLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := s.gw.ClearLogs(); err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "message": "日志文件已清空"})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(htmlTemplate))
}

const htmlTemplate = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>NCMM 飞书 / Lark 机器人管理面板</title>
  <style>
    :root {
      --bg: #0f172a; --card: #1e293b; --border: #334155;
      --text: #f8fafc; --text-muted: #94a3b8;
      --primary: #38bdf8; --success: #22c55e; --warn: #eab308; --error: #ef4444;
    }
    * { box-sizing: border-box; margin: 0; padding: 0; }
    body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background: var(--bg); color: var(--text); line-height: 1.6; padding: 24px; }
    .container { max-width: 820px; margin: 0 auto; }
    header { display: flex; justify-content: space-between; align-items: center; margin-bottom: 24px; padding-bottom: 16px; border-bottom: 1px solid var(--border); flex-wrap: wrap; gap: 12px; }
    .title-area h1 { font-size: 22px; font-weight: 700; }
    .status-badge { display: inline-flex; align-items: center; gap: 8px; padding: 6px 14px; border-radius: 999px; font-size: 13px; font-weight: 600; background: #1e293b; border: 1px solid var(--border); }
    .dot { width: 10px; height: 10px; border-radius: 50%; background: var(--text-muted); }
    .dot.connected { background: var(--success); box-shadow: 0 0 8px var(--success); }
    .dot.connecting { background: var(--warn); }
    .dot.error { background: var(--error); }
    .card { background: var(--card); border: 1px solid var(--border); border-radius: 12px; padding: 22px; margin-bottom: 18px; }
    .card h2 { font-size: 16px; margin-bottom: 14px; color: var(--primary); }
    .form-group { margin-bottom: 14px; }
    .form-group label { display: block; font-size: 13px; font-weight: 600; margin-bottom: 5px; }
    .form-group input[type="text"], .form-group input[type="password"], .form-group input[type="number"], .form-group select {
      width: 100%; padding: 9px 12px; background: #0f172a; border: 1px solid var(--border); border-radius: 8px; color: var(--text); font-size: 14px;
    }
    .btn-group { display: flex; gap: 10px; flex-wrap: wrap; margin-top: 16px; }
    button { padding: 9px 16px; border-radius: 8px; border: none; font-size: 14px; font-weight: 600; cursor: pointer; }
    .btn-primary { background: var(--primary); color: #0f172a; }
    .btn-secondary { background: #334155; color: var(--text); }
    .grid-2 { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
    .grid-3 { display: grid; grid-template-columns: 1fr 1fr 1fr; gap: 14px; }
    .history-table { width: 100%; border-collapse: collapse; font-size: 13px; }
    .history-table th, .history-table td { text-align: left; padding: 8px 10px; border-bottom: 1px solid var(--border); }
    #toast { position: fixed; bottom: 24px; right: 24px; padding: 12px 20px; border-radius: 8px; font-size: 14px; font-weight: 600; display: none; z-index: 999; color: #fff; }
  </style>
</head>
<body>
  <div class="container">
    <header>
      <div class="title-area"><h1>🐦 NCMM 飞书 / Lark 机器人管理面板</h1></div>
      <div class="status-badge">
        <span id="statusDot" class="dot"></span>
        <span id="statusText">加载中...</span>
      </div>
    </header>

    <div class="card">
      <h2>⚙️ 飞书自建应用配置</h2>
      <form id="cfgForm">
        <div class="form-group">
          <label><input type="checkbox" id="auto_notify" checked> 开启系统通知推送（自动同步宿主 notify.yaml，发送彩色飞书卡片）</label>
        </div>
        <div class="form-group">
          <label>平台版本</label>
          <select id="domain">
            <option value="feishu">飞书（国内版 open.feishu.cn）</option>
            <option value="lark">Lark（海外国际版 open.larksuite.com）</option>
          </select>
        </div>
        <div class="grid-2">
          <div class="form-group">
            <label>App ID *</label>
            <input type="text" id="app_id" placeholder="形如 cli_xxxxxxxx" required>
          </div>
          <div class="form-group">
            <label>App Secret *</label>
            <input type="password" id="app_secret" placeholder="自建应用凭证密钥" required>
          </div>
        </div>
        <div class="form-group">
          <label>管理员 / 推送接收 ID（可选）</label>
          <input type="text" id="admin_open_id" placeholder="留空可直接私聊并自动记住；也可手动填 Open ID (ou_xxx) 或对话 ID (oc_xxx)，支持逗号分隔">
        </div>
        <div class="grid-3">
          <div class="form-group">
            <label>服务端口 (Port)</label>
            <input type="number" id="port" value="5608">
          </div>
          <div class="form-group">
            <label>监听地址 (Host)</label>
            <input type="text" id="host" value="127.0.0.1">
          </div>
          <div class="form-group">
            <label>任务超时 (分钟)</label>
            <input type="number" id="exec_timeout_minutes" value="60">
          </div>
        </div>
        <div class="grid-2">
          <div class="form-group">
            <label>NCMM_HOME</label>
            <input type="text" id="ncmm_home" placeholder="自动探测">
          </div>
          <div class="form-group">
            <label>NCMM_EXE</label>
            <input type="text" id="ncmm_exe" placeholder="自动探测">
          </div>
        </div>
        <div class="btn-group">
          <button type="submit" class="btn-primary">💾 保存配置并应用</button>
          <button type="button" class="btn-secondary" id="btnTestToken">⚡ 测试凭证连接</button>
          <button type="button" class="btn-secondary" id="btnTestNotify">📨 发送测试卡片</button>
        </div>
      </form>
    </div>

    <div class="card">
      <h2>📜 最近卡片推送日志</h2>
      <table class="history-table">
        <thead><tr><th>时间</th><th>标题</th><th>状态</th></tr></thead>
        <tbody id="historyBody"><tr><td colspan="3" style="text-align:center;color:var(--text-muted)">暂无推送记录</td></tr></tbody>
      </table>
    </div>
  </div>
  <div id="toast"></div>
  <script>
    function showToast(msg, isErr) {
      const t = document.getElementById('toast');
      t.innerText = msg; t.style.background = isErr ? '#ef4444' : '#22c55e'; t.style.display = 'block';
      setTimeout(() => { t.style.display = 'none'; }, 3000);
    }
    async function fetchStatus() {
      try {
        const data = await (await fetch('/api/status')).json();
        if (data.config) {
          document.getElementById('auto_notify').checked = data.config.auto_notify !== false;
          document.getElementById('domain').value = data.config.domain || 'feishu';
          document.getElementById('app_id').value = data.config.app_id || '';
          document.getElementById('app_secret').value = data.config.app_secret || '';
          document.getElementById('admin_open_id').value = data.config.admin_open_id || '';
          document.getElementById('port').value = data.config.port || 5608;
          document.getElementById('host').value = data.config.host || '127.0.0.1';
          document.getElementById('exec_timeout_minutes').value = data.config.exec_timeout_minutes || 60;
          document.getElementById('ncmm_home').value = data.config.ncmm_home || '';
          document.getElementById('ncmm_exe').value = data.config.ncmm_exe || '';
        }
        const dot = document.getElementById('statusDot'), txt = document.getElementById('statusText');
        dot.className = 'dot ' + data.status;
        if (data.status === 'connected') txt.innerText = '长连接已建立 (监听中)';
        else if (data.status === 'connecting') txt.innerText = '正在建立长连接...';
        else if (data.status === 'error') txt.innerText = '连接异常: ' + (data.last_error || '');
        else txt.innerText = data.has_auth ? '未连接' : '未配置凭据';
        if (data.history && data.history.length > 0) {
          document.getElementById('historyBody').innerHTML = data.history.map(h => {
            const c = (h.status && h.status.includes('成功')) ? '#22c55e' : '#ef4444';
            return '<tr><td>'+h.time+'</td><td>'+h.title+'</td><td style="color:'+c+'">'+h.status+'</td></tr>';
          }).reverse().join('');
        }
      } catch (e) {}
    }
    document.getElementById('cfgForm').addEventListener('submit', async e => {
      e.preventDefault();
      const payload = {
        auto_notify: document.getElementById('auto_notify').checked,
        domain: document.getElementById('domain').value,
        app_id: document.getElementById('app_id').value.trim(),
        app_secret: document.getElementById('app_secret').value.trim(),
        admin_open_id: document.getElementById('admin_open_id').value.trim(),
        port: parseInt(document.getElementById('port').value) || 5608,
        host: document.getElementById('host').value.trim() || '127.0.0.1',
        exec_timeout_minutes: parseInt(document.getElementById('exec_timeout_minutes').value) || 60,
        ncmm_home: document.getElementById('ncmm_home').value.trim(),
        ncmm_exe: document.getElementById('ncmm_exe').value.trim(),
      };
      const d = await (await fetch('/api/config', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify(payload) })).json();
      showToast(d.success ? '✅ 配置已保存并重启长连接！' : ('❌ ' + (d.error || '失败')), !d.success);
      setTimeout(fetchStatus, 1500);
    });
    document.getElementById('btnTestToken').addEventListener('click', async () => {
      const d = await (await fetch('/api/test_token', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({
        domain: document.getElementById('domain').value,
        app_id: document.getElementById('app_id').value.trim(),
        app_secret: document.getElementById('app_secret').value.trim(),
      })})).json();
      showToast(d.success ? ('🎉 ' + d.message) : ('❌ ' + (d.error || '失败')), !d.success);
    });
    document.getElementById('btnTestNotify').addEventListener('click', async () => {
      const d = await (await fetch('/api/test_notify', { method: 'POST' })).json();
      showToast(d.success ? '✅ 测试卡片已发送！' : ('❌ ' + (d.error || '失败')), !d.success);
      setTimeout(fetchStatus, 1000);
    });
    fetchStatus();
    setInterval(fetchStatus, 5000);
  </script>
</body>
</html>`
