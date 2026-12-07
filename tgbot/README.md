# NCMM Telegram 机器人伴生插件 (ncmm-tgbot)

专为 [NCMM (网易云音乐任务助手)](https://github.com/3899/ncmm) 打造的 Telegram 机器人伴生插件。

## ✨ 核心特性

- **零公网端口映射**：采用 Telegram Long Polling 主动出站轮询，内网、Windows、Docker 均可即装即用。
- **国内网络友好**：内置 **HTTP / SOCKS5 代理** 与 **自定义 API 反代地址** 配置项。
- **二维码图片 + 一键按钮扫码**：发送 `/login` 直接收到 `qrcode.png` 二维码图片 + 可点击授权按钮，电脑/手机都能秒登。
- **内联快捷按钮**：`/help`、`/status`、`/log` 附带可点击按钮，支持原地点击「🔄 刷新日志」不刷屏。
- **全套 `ncmm` 控制命令**：`/phone`（默认 iOS 免滑块短信登录）、`/cookie` 与直接发 `.txt/.json` 文件更新、`/run`、`/yunbei`、`/rank`、`/exec`、`/log`、`/stop`、`/update`。
- **多机器人共存**：通过宿主 `notify.yaml` 的 `webhooks` 多目标列表自动注册（默认端口 `5607`），可与 QQ、飞书插件同时运行互不冲突；支持逗号分隔多位管理员。

## 🚀 3 分钟配置指南

### 第一步：向 `@BotFather` 申请 Bot Token

1. 打开 Telegram，搜索官方机器人 **`@BotFather`** 并点 `Start`；
2. 发送 `/newbot`；
3. 按提示输入机器人显示名（如 `我的网易云助手`）和英文用户名（必须以 `bot` 结尾，如 `my_ncmm_123_bot`）；
4. 复制 `@BotFather` 回复的 **`HTTP API Token`**（形如 `123456789:AAF...`）。

### 第二步：在 `ncmm web` 插件中心填写配置

1. 打开 `ncmm web` ➔ **插件中心** ➔ 找到 **Telegram 机器人助手** ➔ 点击 **【⚙️ 在线配置】**；
2. 填入刚才复制的 **Bot Token**（如果国内网络直连不上，填上你的代理地址如 `http://127.0.0.1:7890` 或反代地址）；
3. 保存配置并启动服务。

### 第三步：绑定管理员

1. 打开你刚创建的 Telegram 机器人，发送 `/start` 或 `/myid`；
2. 直接回复 `/bind` 即可将当前账号绑定为管理员（如需多位管理员，在配置页「管理员 Chat ID」中用英文逗号隔开填入）。

## 💬 常用指令一览

| 指令 | 说明 | 示例 |
| :--- | :--- | :--- |
| `/help` / `/start` | 打开功能菜单与快捷按钮面板 | `/help` |
| `/status` | 查看宿主版本、运行状态、代理池与账号列表 | `/status` |
| `/run` | 执行批量或单项任务（`task`/`fast`/`slow`/`sign`/`yunbei`/`fansgroup` 等） | `/run fast` / `/run sign` |
| `/yunbei` | 独立云贝中心任务 | `/yunbei chest,rain` |
| `/rank` | 查询听歌总数、周榜、总榜与最近播放 | `/rank` / `/rank fan1.json` |
| `/login` | 扫码登录（发二维码图 + 授权按钮） | `/login` / `/login main` |
| `/phone` | 手机验证码登录（默认 iOS 免滑块，可选 `--mode pc`） | `/phone 13800000000` |
| `/cookie` / 发文件 | 粘贴 Cookie 或发送 `.txt/.json` 文件自动识别更新 | `/cookie MUSIC_U=...` |
| `/exec` | 远程执行任意 `ncmm` 子命令 | `/exec musician-sign` |
| `/log` | 查看实时或最近一次执行日志（支持按钮原地刷新） | `/log` / `/log 30` |
| `/stop` | 中止当前正在后台运行的任务 | `/stop` |
| `/update` | 检查或应用 `ncmm` 宿主更新 | `/update` / `/update apply` |
| `/cancel` | 取消进行中的登录会话 | `/cancel` |
| `/myid` / `/bind` | 查询 Chat ID / 绑定管理员 | `/bind` |
