# NCMM 机器人伴生插件合集 (ncmm-bot)

专为 [NCMM (网易云音乐任务助手)](https://github.com/3899/ncmm) 打造的官方多平台机器人伴生插件仓库。

本仓库共享统一核心（`core/`），一次发布自动构建 **QQ / Telegram / 飞书（Lark）** 三个独立插件包，用户在 `ncmm web` 插件市场按需安装即可，互不捆绑、可同时共存！

## 📦 包含插件

| 插件 | 目录 | 在线安装标识 | 默认端口 | 特色亮点 |
| :--- | :--- | :--- | :--- | :--- |
| **QQ 机器人助手** | [`qqbot/`](./qqbot/README.md) | `crossgg/ncmm-bot#qqbot` | `5606` | 腾讯官方 API v2 WebSocket 长连接、官网完整扫码链接（4.5 分钟内被动回复省配额）、`.txt/.json` 文件更新 Cookie |
| **Telegram 机器人助手** | [`tgbot/`](./tgbot/README.md) | `crossgg/ncmm-bot#tgbot` | `5607` | 纯出站 Long Polling、内置 HTTP/SOCKS5 代理与 API 反代、扫码发图+授权按钮、内联快捷按钮与原地刷新日志 |
| **飞书 / Lark 机器人助手** | [`feishu/`](./feishu/README.md) | `crossgg/ncmm-bot#feishu` | `5608` | 飞书官方 WebSocket 长连接、支持国内飞书/海外 Lark 切换、彩色交互卡片通知与扫码卡片 |

## 🚀 安装方式

### 方式一：在 `ncmm web` 插件市场一键安装（推荐）
打开 `ncmm web` ➔ **插件中心** ➔ **在线插件市场**，点击对应机器人卡片的 **「一键安装」** 即可。

### 方式二：命令行按需安装
```bash
# 按需安装任意一个或多个
ncmm plugin install crossgg/ncmm-bot#qqbot
ncmm plugin install crossgg/ncmm-bot#tgbot
ncmm plugin install crossgg/ncmm-bot#feishu
```

## 🛠️ 本地编译与发版

### 1. 本地一键编译输出到 `plugins/ncmm-{qqbot,tgbot,feishu}/`
Windows 可直接双击 `scripts\build.bat`，或在 `ncmm-bot` 目录运行（全平台通用）：
```bash
go run ./scripts/build.go
```
编译脚本会自动保留各目录中已有的 `config.yaml` 与 `source.json`。

### 2. 打标签自动发布全平台安装包
```bash
git tag v1.1.0
git push origin v1.1.0
```
GitHub Actions 会自动运行全部单元测试，并调用 GoReleaser 编译发布 Windows / Linux / macOS 全平台 18 个压缩包至同一个 Release。
