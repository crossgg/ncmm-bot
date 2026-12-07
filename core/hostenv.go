package botcore

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ParseAdminIDs 解析逗号/分号/空白分隔的管理员 ID 列表（去重保序）。
func ParseAdminIDs(raw string) []string {
	replacer := strings.NewReplacer("，", ",", "；", ",", ";", ",", "\n", ",", "\r", ",", "\t", ",")
	normalized := replacer.Replace(raw)
	parts := strings.Split(normalized, ",")
	var ids []string
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		for _, tok := range strings.Fields(p) {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if _, ok := seen[tok]; ok {
				continue
			}
			seen[tok] = struct{}{}
			ids = append(ids, tok)
		}
	}
	return ids
}

// IsAdmin 判断 senderID 是否在管理员 ID 列表中。
func IsAdmin(raw, senderID string) bool {
	senderID = strings.TrimSpace(senderID)
	if senderID == "" {
		return false
	}
	for _, id := range ParseAdminIDs(raw) {
		if id == senderID {
			return true
		}
	}
	return false
}

// DetectHostEnv 多级自动探测 ncmm 主目录与可执行文件路径。
func DetectHostEnv(curHome, curExe string) (home string, exePath string) {
	home = strings.TrimSpace(curHome)
	exePath = strings.TrimSpace(curExe)

	// --- A. 探测 NCMM_HOME ---
	if envHome := strings.TrimSpace(os.Getenv("NCMM_HOME")); envHome != "" && (home == "" || !IsNCMMDir(home)) {
		home = filepath.Clean(envHome)
	}
	if home == "" || !IsNCMMDir(home) {
		if envCfg := strings.TrimSpace(os.Getenv("NCMM_CONFIG_PATH")); envCfg != "" && FileExists(envCfg) {
			cfgDir := filepath.Dir(envCfg)
			if strings.EqualFold(filepath.Base(cfgDir), "config") || strings.EqualFold(filepath.Base(cfgDir), "run") {
				parent := filepath.Dir(cfgDir)
				if IsNCMMDir(parent) {
					home = filepath.Clean(parent)
				}
			}
			if home == "" || !IsNCMMDir(home) {
				home = filepath.Clean(cfgDir)
			}
		}
	}
	if home == "" || !IsNCMMDir(home) {
		if selfExe, err := os.Executable(); err == nil {
			curDir := filepath.Dir(selfExe)
			for _, candidate := range []string{
				filepath.Clean(filepath.Join(curDir, "..", "..")),
				filepath.Clean(filepath.Join(curDir, "..")),
			} {
				if IsNCMMDir(candidate) {
					home = candidate
					break
				}
			}
		}
	}
	if home == "" || !IsNCMMDir(home) {
		if wd, err := os.Getwd(); err == nil {
			for _, candidate := range []string{
				filepath.Clean(filepath.Join(wd, "..", "..")),
				filepath.Clean(filepath.Join(wd, "..")),
				filepath.Clean(wd),
			} {
				if IsNCMMDir(candidate) {
					home = candidate
					break
				}
			}
		}
	}

	// --- B. 探测 ncmm / ncmm.exe 可执行文件 ---
	if exePath != "" && FileExists(exePath) {
		return home, exePath
	}

	exeName := "ncmm"
	if IsWindows() {
		exeName = "ncmm.exe"
	}

	if envExe := strings.TrimSpace(os.Getenv("NCMM_EXE")); envExe != "" && FileExists(envExe) {
		exePath = filepath.Clean(envExe)
		log.Printf("[BotCore-Config] 通过 NCMM_EXE 环境变量检测到宿主程序: %s", exePath)
		return home, exePath
	}

	if home != "" {
		candidate := filepath.Clean(filepath.Join(home, exeName))
		if FileExists(candidate) {
			exePath = candidate
			log.Printf("[BotCore-Config] 在 NCMM_HOME 目录下检测到宿主程序: %s", exePath)
			return home, exePath
		}
	}

	if lp, err := exec.LookPath(exeName); err == nil && lp != "" {
		if absLp, err := filepath.Abs(lp); err == nil && FileExists(absLp) {
			exePath = absLp
			log.Printf("[BotCore-Config] 通过系统 PATH 检测到宿主程序: %s", exePath)
			return home, exePath
		}
	}

	if selfExe, err := os.Executable(); err == nil {
		curDir := filepath.Dir(selfExe)
		for _, c := range []string{
			filepath.Join(curDir, "..", "..", exeName),
			filepath.Join(curDir, "..", exeName),
			filepath.Join(curDir, exeName),
		} {
			cClean := filepath.Clean(c)
			if FileExists(cClean) {
				exePath = cClean
				log.Printf("[BotCore-Config] 通过插件目录父级检测到宿主程序: %s", exePath)
				return home, exePath
			}
		}
	}

	if wd, err := os.Getwd(); err == nil {
		for _, c := range []string{
			filepath.Join(wd, exeName),
			filepath.Join(wd, "..", "..", exeName),
			filepath.Join(wd, "..", exeName),
		} {
			cClean := filepath.Clean(c)
			if FileExists(cClean) {
				exePath = cClean
				log.Printf("[BotCore-Config] 通过工作目录检测到宿主程序: %s", exePath)
				return home, exePath
			}
		}
	}

	return home, exePath
}

// FindHostConfigPath 探测宿主 config.yaml 路径（优先 NCMM_CONFIG_PATH，兼容根目录、config/、run/）。
func FindHostConfigPath(ncmmHome string) string {
	if envCfg := strings.TrimSpace(os.Getenv("NCMM_CONFIG_PATH")); envCfg != "" && envCfg != "default" && FileExists(envCfg) {
		return filepath.Clean(envCfg)
	}
	if ncmmHome == "" {
		ncmmHome = "."
	}
	candidates := []string{
		filepath.Join(ncmmHome, "config.yaml"),
		filepath.Join(ncmmHome, "config.yml"),
		filepath.Join(ncmmHome, "config", "config.yaml"),
		filepath.Join(ncmmHome, "config", "config.yml"),
		filepath.Join(ncmmHome, "run", "config.yaml"),
		filepath.Join(ncmmHome, "run", "config.yml"),
	}
	for _, p := range candidates {
		if FileExists(p) {
			return filepath.Clean(p)
		}
	}
	return ""
}

// FindHostNotifyPath 定位宿主 notify.yaml 路径。
func FindHostNotifyPath(ncmmHome string) string {
	if envNotify := strings.TrimSpace(os.Getenv("NCMM_NOTIFY_FILE")); envNotify != "" {
		if filepath.IsAbs(envNotify) {
			return filepath.Clean(envNotify)
		}
		if ncmmHome != "" {
			return filepath.Clean(filepath.Join(ncmmHome, envNotify))
		}
	}
	if ncmmHome == "" {
		ncmmHome = "."
	}
	// 如果 config.yaml 存在于某个目录，优先与 config.yaml 同目录的 notify.yaml
	if cfgPath := FindHostConfigPath(ncmmHome); cfgPath != "" {
		near := filepath.Join(filepath.Dir(cfgPath), "notify.yaml")
		if FileExists(near) {
			return near
		}
	}
	rootFile := filepath.Join(ncmmHome, "notify.yaml")
	if FileExists(rootFile) {
		return rootFile
	}
	for _, alt := range []string{
		filepath.Join(ncmmHome, "config", "notify.yaml"),
		filepath.Join(ncmmHome, "run", "notify.yaml"),
	} {
		if FileExists(alt) {
			return alt
		}
	}
	return rootFile
}

// SyncHostNotify 无损同步宿主 notify.yaml 中的 webhooks 多目标列表。
// 每个机器人插件仅管理自身 name / 本地端口对应的条目，多插件共存互不覆盖，也不破坏用户手动配置的 webhook。
func SyncHostNotify(ncmmHome, pluginName string, port int, enabled bool) error {
	if strings.TrimSpace(ncmmHome) == "" || strings.TrimSpace(pluginName) == "" {
		return nil
	}
	if port <= 0 {
		port = 5606
	}
	targetFile := FindHostNotifyPath(ncmmHome)
	webhookURL := fmt.Sprintf("http://127.0.0.1:%d/notify", port)

	if !FileExists(targetFile) {
		if !enabled {
			return nil
		}
		initialContent := fmt.Sprintf(`# ncmm 通知通道配置
# 由 ncmm-%s 自动生成并管理本地 Webhook 通道

webhooks:
  - name: %s
    enabled: true
    url: "%s"
    method: POST
`, pluginName, pluginName, webhookURL)
		if err := os.MkdirAll(filepath.Dir(targetFile), 0755); err != nil {
			return fmt.Errorf("创建通知配置目录失败: %w", err)
		}
		if err := os.WriteFile(targetFile, []byte(initialContent), 0644); err != nil {
			return fmt.Errorf("写入通知配置文件失败: %w", err)
		}
		log.Printf("[%s-Notify] 已自动创建并启用宿主通知配置: %s (URL: %s)", pluginName, targetFile, webhookURL)
		return nil
	}

	data, err := os.ReadFile(targetFile)
	if err != nil {
		return fmt.Errorf("读取宿主通知文件失败: %w", err)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("解析宿主通知文件失败: %w", err)
	}
	if doc.Kind == 0 {
		doc.Kind = yaml.DocumentNode
	}
	if len(doc.Content) == 0 {
		doc.Content = append(doc.Content, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("宿主通知文件根节点不是 Map 格式")
	}

	// 兼容旧版 qqbot：如果单数 webhook 指向本插件完全相同的本地回环端口，则平滑停用旧单数项，统一迁入 webhooks 列表（绝不触碰用户自定义外部 webhook）
	if legacyWebhook := findMapNode(root, "webhook"); legacyWebhook != nil && legacyWebhook.Kind == yaml.MappingNode {
		legacyURL := strings.TrimSpace(getMapFieldValue(legacyWebhook, "url"))
		if legacyURL == webhookURL || (pluginName == "qqbot" && isLocalNotifyURL(legacyURL, port)) {
			setOrUpdateMapField(legacyWebhook, "enabled", "false", "!!bool")
		}
	}

	webhooksNode := findMapNode(root, "webhooks")
	if webhooksNode == nil {
		if !enabled {
			return writeYAMLDoc(targetFile, &doc)
		}
		webhooksNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "webhooks"},
			webhooksNode,
		)
	}
	if webhooksNode.Kind != yaml.SequenceNode {
		return fmt.Errorf("webhooks 节点格式异常（期望列表格式）")
	}

	var matchedItem *yaml.Node
	for _, item := range webhooksNode.Content {
		if item == nil || item.Kind != yaml.MappingNode {
			continue
		}
		itemName := strings.TrimSpace(getMapFieldValue(item, "name"))
		itemURL := strings.TrimSpace(getMapFieldValue(item, "url"))
		if strings.EqualFold(itemName, pluginName) || itemURL == webhookURL {
			matchedItem = item
			break
		}
	}

	if matchedItem == nil {
		if enabled {
			newItem := &yaml.Node{
				Kind: yaml.MappingNode,
				Tag:  "!!map",
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: "name"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: pluginName},
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: "enabled"},
					{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: "url"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: webhookURL},
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: "method"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: "POST"},
				},
			}
			webhooksNode.Content = append(webhooksNode.Content, newItem)
		}
	} else {
		setOrUpdateMapField(matchedItem, "name", pluginName, "!!str")
		if enabled {
			setOrUpdateMapField(matchedItem, "enabled", "true", "!!bool")
			setOrUpdateMapField(matchedItem, "url", webhookURL, "!!str")
			if getMapFieldValue(matchedItem, "method") == "" {
				setOrUpdateMapField(matchedItem, "method", "POST", "!!str")
			}
		} else {
			setOrUpdateMapField(matchedItem, "enabled", "false", "!!bool")
		}
	}

	if err := writeYAMLDoc(targetFile, &doc); err != nil {
		return err
	}
	log.Printf("[%s-Notify] 已无损同步宿主通知配置: %s (enabled=%v, url=%s)", pluginName, targetFile, enabled, webhookURL)
	return nil
}

func writeYAMLDoc(targetFile string, doc *yaml.Node) error {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("格式化通知配置失败: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("格式化通知配置失败: %w", err)
	}
	if err := os.WriteFile(targetFile, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("保存宿主通知文件失败: %w", err)
	}
	return nil
}

func isLocalNotifyURL(u string, port int) bool {
	u = strings.ToLower(strings.TrimSpace(u))
	return u == fmt.Sprintf("http://127.0.0.1:%d/notify", port) ||
		u == fmt.Sprintf("http://localhost:%d/notify", port)
}

func findMapNode(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func getMapFieldValue(m *yaml.Node, key string) string {
	if n := findMapNode(m, key); n != nil {
		return n.Value
	}
	return ""
}

func setOrUpdateMapField(m *yaml.Node, key, val, tag string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1].Value = val
			m.Content[i+1].Tag = tag
			return
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: val},
	)
}

// IsNCMMDir 判断目录是否为 ncmm 宿主目录。
func IsNCMMDir(dir string) bool {
	return FileExists(filepath.Join(dir, "config.yaml")) ||
		FileExists(filepath.Join(dir, "config", "config.yaml")) ||
		FileExists(filepath.Join(dir, "run", "config.yaml")) ||
		FileExists(filepath.Join(dir, "ncmm.exe")) ||
		FileExists(filepath.Join(dir, "ncmm"))
}

// FileExists 判断路径是否存在且不是目录。
func FileExists(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// IsWindows 判断当前是否 Windows 环境。
func IsWindows() bool {
	return strings.ToLower(os.Getenv("OS")) == "windows_nt" || filepath.Separator == '\\'
}

// ResolveAccountPath 将配置中的账号路径解析为本地绝对/可用路径。
func ResolveAccountPath(home, path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "${HOME}") {
		uHome := home
		if uHome == "" {
			if uh, err := os.UserHomeDir(); err == nil {
				uHome = uh
			}
		}
		if uHome != "" {
			path = filepath.Join(uHome, strings.TrimPrefix(path, "${HOME}"))
		}
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(home, path))
}

// CleanExpiredTempDirs 清理临时目录下超过指定时长的子文件与子目录。
func CleanExpiredTempDirs(tmpBase string, maxAge time.Duration) {
	entries, err := os.ReadDir(tmpBase)
	if err != nil {
		return
	}
	now := time.Now()
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > maxAge {
			_ = os.RemoveAll(filepath.Join(tmpBase, entry.Name()))
		}
	}
}
