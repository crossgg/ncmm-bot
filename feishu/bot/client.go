package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

const (
	DomainFeishu = "feishu"
	DomainLark   = "lark"
)

func ResolveBaseURL(domain string) string {
	if strings.EqualFold(strings.TrimSpace(domain), DomainLark) {
		return lark.LarkBaseUrl
	}
	return lark.FeishuBaseUrl
}

type Client struct {
	mu        sync.RWMutex
	appID     string
	appSecret string
	domain    string
	sdk       *lark.Client
	httpCli   *http.Client
}

func NewClient(appID, appSecret, domain string) *Client {
	c := &Client{
		httpCli: &http.Client{Timeout: 15 * time.Second},
	}
	c.UpdateConfig(appID, appSecret, domain)
	return c
}

func (c *Client) UpdateConfig(appID, appSecret, domain string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.appID = strings.TrimSpace(appID)
	c.appSecret = strings.TrimSpace(appSecret)
	if strings.EqualFold(strings.TrimSpace(domain), DomainLark) {
		c.domain = DomainLark
	} else {
		c.domain = DomainFeishu
	}
	c.sdk = lark.NewClient(
		c.appID,
		c.appSecret,
		lark.WithOpenBaseUrl(ResolveBaseURL(c.domain)),
		lark.WithLogLevel(larkcore.LogLevelWarn),
	)
}

func (c *Client) Credentials() (appID, appSecret, domain, baseURL string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.appID, c.appSecret, c.domain, ResolveBaseURL(c.domain)
}

func (c *Client) sdkClient() (*lark.Client, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.appID == "" || c.appSecret == "" {
		return nil, fmt.Errorf("飞书应用 App ID 或 App Secret 未配置")
	}
	return c.sdk, nil
}

// TestCredentials 校验 App ID 与 App Secret 是否能正常换取 tenant_access_token。
func (c *Client) TestCredentials(ctx context.Context) error {
	appID, appSecret, _, baseURL := c.Credentials()
	if appID == "" || appSecret == "" {
		return fmt.Errorf("App ID 或 App Secret 不能为空")
	}

	body, _ := json.Marshal(map[string]string{
		"app_id":     appID,
		"app_secret": appSecret,
	})
	url := strings.TrimRight(baseURL, "/") + "/open-apis/auth/v3/tenant_access_token/internal"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return fmt.Errorf("连接飞书开放平台失败: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var res struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("解析认证响应失败 (HTTP %d): %s", resp.StatusCode, string(raw))
	}
	if res.Code != 0 || res.TenantAccessToken == "" {
		return fmt.Errorf("飞书凭证校验失败 (code=%d): %s", res.Code, res.Msg)
	}
	return nil
}

// ResolveReceiveIDType 根据飞书 ID 前缀自动判断 receive_id_type，兼容 open_id (ou_)、chat_id (oc_)、union_id (on_)。
func ResolveReceiveIDType(targetID string) string {
	s := strings.ToLower(strings.TrimSpace(targetID))
	switch {
	case strings.HasPrefix(s, "oc_"):
		return "chat_id"
	case strings.HasPrefix(s, "on_"):
		return "union_id"
	default:
		return "open_id"
	}
}

// SendText 向指定 open_id / chat_id 发送纯文本消息。
func (c *Client) SendText(ctx context.Context, targetID, text string) error {
	cli, err := c.sdkClient()
	if err != nil {
		return err
	}
	targetID = strings.TrimSpace(targetID)
	contentBytes, _ := json.Marshal(map[string]string{"text": text})
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(ResolveReceiveIDType(targetID)).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(targetID).
			MsgType("text").
			Content(string(contentBytes)).
			Build()).
		Build()

	resp, err := cli.Im.Message.Create(ctx, req)
	if err != nil {
		return fmt.Errorf("发送飞书文本消息失败: %w", err)
	}
	if !resp.Success() {
		return fmt.Errorf("发送飞书文本消息错误 (code=%d): %s", resp.Code, resp.Msg)
	}
	return nil
}

// SendCard 向指定 open_id / chat_id 发送飞书交互卡片（Interactive Card）。
func (c *Client) SendCard(ctx context.Context, targetID, cardJSON string) error {
	cli, err := c.sdkClient()
	if err != nil {
		return err
	}
	targetID = strings.TrimSpace(targetID)
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(ResolveReceiveIDType(targetID)).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(targetID).
			MsgType("interactive").
			Content(cardJSON).
			Build()).
		Build()

	resp, err := cli.Im.Message.Create(ctx, req)
	if err != nil {
		return fmt.Errorf("发送飞书卡片失败: %w", err)
	}
	if !resp.Success() {
		return fmt.Errorf("发送飞书卡片错误 (code=%d): %s", resp.Code, resp.Msg)
	}
	return nil
}

// UploadImage 上传消息图片（用于扫码二维码）并返回 image_key。
func (c *Client) UploadImage(ctx context.Context, imgBytes []byte) (string, error) {
	cli, err := c.sdkClient()
	if err != nil {
		return "", err
	}
	req := larkim.NewCreateImageReqBuilder().
		Body(larkim.NewCreateImageReqBodyBuilder().
			ImageType("message").
			Image(bytes.NewReader(imgBytes)).
			Build()).
		Build()

	resp, err := cli.Im.Image.Create(ctx, req)
	if err != nil {
		return "", fmt.Errorf("上传飞书图片失败: %w", err)
	}
	if !resp.Success() {
		return "", fmt.Errorf("上传飞书图片错误 (code=%d): %s", resp.Code, resp.Msg)
	}
	if resp.Data == nil || resp.Data.ImageKey == nil || *resp.Data.ImageKey == "" {
		return "", fmt.Errorf("上传飞书图片未返回 image_key")
	}
	return *resp.Data.ImageKey, nil
}

// DownloadMessageFile 下载用户私聊发送的文件资源（如 .txt / .json Cookie 文件）。
func (c *Client) DownloadMessageFile(ctx context.Context, messageID, fileKey string) ([]byte, error) {
	cli, err := c.sdkClient()
	if err != nil {
		return nil, err
	}
	req := larkim.NewGetMessageResourceReqBuilder().
		MessageId(messageID).
		FileKey(fileKey).
		Type("file").
		Build()

	resp, err := cli.Im.MessageResource.Get(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("下载飞书文件失败: %w", err)
	}
	if !resp.Success() {
		return nil, fmt.Errorf("下载飞书文件错误 (code=%d): %s", resp.Code, resp.Msg)
	}
	if resp.File == nil {
		return nil, fmt.Errorf("下载飞书文件响应内容为空")
	}
	return io.ReadAll(io.LimitReader(resp.File, 1024*1024))
}

// CardTemplateColor 根据消息级别返回飞书卡片顶部横幅主题色。
func CardTemplateColor(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "error":
		return "red"
	case "warn", "warning":
		return "orange"
	case "success":
		return "green"
	default:
		return "blue"
	}
}

// BuildInfoCard 构造带彩色标题栏的通用信息/通知卡片 JSON。
func BuildInfoCard(title, timeStr, content, level string) string {
	elements := make([]map[string]any, 0, 3)
	if strings.TrimSpace(timeStr) != "" {
		elements = append(elements, map[string]any{
			"tag": "note",
			"elements": []map[string]any{
				{"tag": "plain_text", "content": "🕒 时间：" + timeStr},
			},
		})
	}
	elements = append(elements, map[string]any{
		"tag": "div",
		"text": map[string]any{
			"tag":     "lark_md",
			"content": content,
		},
	})

	card := map[string]any{
		"config": map[string]any{
			"wide_screen_mode": true,
		},
		"header": map[string]any{
			"template": CardTemplateColor(level),
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
		},
		"elements": elements,
	}
	b, _ := json.Marshal(card)
	return string(b)
}

// BuildQRCodeCard 构造带内嵌二维码图片与一键跳转授权按钮的飞书扫码卡片 JSON。
func BuildQRCodeCard(targetDesc, authURL, imageKey string) string {
	elements := []map[string]any{
		{
			"tag": "div",
			"text": map[string]any{
				"tag":     "lark_md",
				"content": fmt.Sprintf("**登录目标**：%s\n请使用手机扫描下方二维码，或直接点击蓝色按钮打开网易云音乐确认授权。\n⏰ 有效时间 5 分钟，发送 `/cancel` 可随时取消。", targetDesc),
			},
		},
	}

	if strings.TrimSpace(imageKey) != "" {
		elements = append(elements, map[string]any{
			"tag":     "img",
			"img_key": imageKey,
			"mode":    "fit_horizontal",
			"alt": map[string]any{
				"tag":     "plain_text",
				"content": "网易云音乐扫码登录二维码",
			},
		})
	}

	elements = append(elements, map[string]any{
		"tag": "action",
		"actions": []map[string]any{
			{
				"tag":  "button",
				"type": "primary",
				"text": map[string]any{
					"tag":     "plain_text",
					"content": "👉 点击打开网易云音乐确认授权",
				},
				"url": authURL,
			},
		},
	})

	card := map[string]any{
		"config": map[string]any{
			"wide_screen_mode": true,
		},
		"header": map[string]any{
			"template": "blue",
			"title": map[string]any{
				"tag":     "plain_text",
				"content": "📱 网易云音乐扫码授权登录",
			},
		},
		"elements": elements,
	}
	b, _ := json.Marshal(card)
	return string(b)
}
