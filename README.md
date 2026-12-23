# 私人导航站

一个单用户、私有部署的个人网页导航站。前端文件通过 Go `embed` 嵌入程序，最终只需要部署一个可执行文件和一个数据文件，不依赖 Docker、数据库服务或第三方前端资源。

## 功能

- 单用户用户名 + 密码登录（无 TOTP）；服务端多页面渲染，不是单页面应用
- 每个受保护请求先认证：认证失败直接返回登录页，认证成功直接返回导航页
- 分类、标签、别名、备注、置顶、拖拽排序
- 批量整理：本地筛选后一次移动分类（含未分类）、增删标签、置顶、开关服务状态检测或删除，并标出重复网址；被筛选隐藏的链接不会被误选提交
- 可选的每链接服务状态检测（默认关闭）：只检测勾选的链接，可设置间隔、超时，并可把 HTTP 401/403 视为在线；首页显示在线/离线和延迟
- 名称/标签/别名/域名模糊搜索，支持拼音全拼和首字母（如 `wangpan` / `wp`）
- 键盘操作：`/` 或 `Ctrl/⌘+K` 搜索，方向键或 `h/j/k/l` 选择卡片，`Enter` 打开，`Alt+1…9` 快速打开，`[`/`]` 切换分类，`e` 编辑，`n` 添加链接，`?` 查看快捷键
- 图标本地缓存：链接图标首次访问时下载到数据文件旁的 `icons/` 目录并缓存 30 天，浏览器不再直接请求各站点图标
- 搜索引擎命令，例如 `g 关键词`、`yt 关键词`
- 常用、最近使用、分类场景切换
- 粘贴网址后自动获取标题、描述和图标（带 SSRF 防护）
- JSON 导入/导出、浏览器书签 HTML 导入
- 本地自动备份与恢复：重要数据修改前和每天自动快照到数据文件旁的 `backups/` 目录，最多保留 30 份；不包含密码哈希和登录会话
- 深色/浅色/跟随系统、紧凑/宽松布局
- 可添加到桌面（Web App Manifest）
- 登录限速、CSRF 防护、安全响应头

## 直接运行

已有对应平台的可执行文件时：

```bash
./private-nav -addr :8080 -data ./data/nav.json
```

然后访问 `http://服务器地址:8080`。首次打开会要求创建管理员用户名和密码。

也可以通过环境变量预先创建账号：

```bash
NAV_USERNAME=admin NAV_PASSWORD='请换成强密码' ./private-nav
```

注意：环境变量只在尚无账号时用于创建账号；账号创建后应从启动配置中移除密码。

## 从源码构建

需要 Go 1.23 或更高版本：

```bash
go test ./...
go build -trimpath -ldflags='-s -w' -o private-nav .
./private-nav
```

交叉编译示例：

```bash
# Linux amd64
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o private-nav-linux-amd64 .

# Linux arm64
GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o private-nav-linux-arm64 .

# Windows amd64
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o private-nav.exe .
```

## 自动发布 Release

推送 `vX.Y.Z` 格式的 tag 后，GitHub Actions 会自动运行 `go vet` 和 `go test`，构建 Linux amd64/arm64 二进制、生成 `SHA256SUMS.txt`，并创建对应的 GitHub Release：

```bash
git tag v1.0.0
git push origin v1.0.0
```

也可以在 GitHub 仓库的 **Actions → Release → Run workflow** 中手动输入版本号发布。带后缀的版本（例如 `v1.0.0-beta.1`）会发布为 prerelease。重复运行同一版本时，会覆盖该 Release 中同名的二进制和校验文件。

## 配置

| 参数 / 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `-addr` / `NAV_ADDR` | `:8080` | 监听地址，例如 `127.0.0.1:8080` |
| `-data` / `NAV_DATA` | `data/nav.json` | 数据文件路径 |
| `NAV_USERNAME` | 空 | 首次启动预创建账号的用户名 |
| `NAV_PASSWORD` | 空 | 首次启动预创建账号的密码 |
| `NAV_COOKIE_SECURE` | `false` | 强制登录 Cookie 只通过 HTTPS 发送 |

## 反向代理与 HTTPS

公网部署时建议只监听本机，再用 Caddy 或 Nginx 提供 HTTPS：

```bash
./private-nav -addr 127.0.0.1:8080 -data /var/lib/private-nav/nav.json
```

Caddy 示例：

```caddyfile
nav.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

程序会根据 `X-Forwarded-Proto: https` 自动给登录 Cookie 加 `Secure`。如果反向代理没有传递该头，可设置 `NAV_COOKIE_SECURE=true`。

## systemd 示例

```ini
[Unit]
Description=Private Nav
After=network.target

[Service]
Type=simple
User=private-nav
WorkingDirectory=/opt/private-nav
ExecStart=/opt/private-nav/private-nav -addr 127.0.0.1:8080 -data /var/lib/private-nav/nav.json
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ReadWritePaths=/var/lib/private-nav

[Install]
WantedBy=multi-user.target
```

## 备份与恢复

程序会在重要数据修改前自动保存快照，并每天保留一份，位置在数据文件旁边的 `backups/` 目录（默认 `data/backups/`），最多保留最近 30 份。点击链接和服务状态检测更新不会触发备份。快照包含链接、分类、搜索引擎和设置，不包含密码哈希和登录会话。

在“导入导出”页面可以手动创建、下载、恢复或删除备份。恢复前会自动备份当前数据，并保留当前账号和登录状态。

也可以手动备份完整数据文件：

```bash
cp data/nav.json nav-backup-$(date +%F).json
```

完整数据文件包含密码哈希和登录会话，请妥善保管，不要放到公开目录。

## 重置密码

忘记密码时，在服务器上执行：

```bash
NAV_USERNAME=admin NAV_PASSWORD='新密码至少8位' ./private-nav -data ./data/nav.json -reset-password
```

这会同时使所有现有登录会话失效。

## 数据说明

所有数据保存在一个 JSON 文件中，程序使用临时文件 + 原子重命名写入。单用户场景下足够可靠，也方便备份和迁移。数据文件权限为 `0600`，请不要把它放到公开 Web 目录中。
