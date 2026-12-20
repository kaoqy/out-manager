# Egress Manager（服务器出口管理器）

自托管的服务器出口管理平台：在宿主机管理上游 SOCKS5 / HTTP CONNECT 出口，开出带认证的本地映射端口；小鸡装客户端后，**新建 TCP 出站自动走所选映射**，SSH 等入站仍走原 IP。

```bash
# 一键安装（预编译二进制，不需要 Go）
sudo bash <(curl -fsSL https://raw.githubusercontent.com/kaoqy/out-manager/main/install.sh)
```

- **服务端**：管理面板（总览 / 上游节点 / 出口映射 / 小鸡接入），多出口轮询，失败自动切换
- **客户端**：`transparent` 模式用 nftables 接管本机新建 TCP 出站；`proxy` 模式只开本地 HTTP CONNECT 代理
- 平台：linux amd64 / arm64；映射数据面为 SOCKS5 + HTTP CONNECT

## 架构

```text
宿主机（服务端）
  管理面板 + API  /api/*
  状态文件 /var/lib/egress-manager/state.json (0600)
  上游节点池  node-1 (SOCKS5) / node-2 (HTTP CONNECT) / ...
       │ 轮询 + 失败重试
       ▼
  出口映射 map-1 → 监听 :20000（SOCKS5 / HTTP CONNECT + 认证）
  出口映射 map-2 → 监听 :20001
       ▲
       │ 内网 SOCKS5（映射独立账号密码）
小鸡（Linux 客户端）
  egress-agent：拉取映射 → 选择 → 0600 配置 → systemd 服务
  透明接管：nftables OUTPUT redirect（仅 ct state new）
    → 读取 SO_ORIGINAL_DST → 经映射 → 上游出口
  入站 SSH / 已有连接：不经过代理，保留原 IP
```

## 功能

**服务端**
- 交互安装：端口、管理员账号、≥12 位密码、客户端可达 URL
- 管理面板：总览、上游节点、出口映射、小鸡接入命令
- 上游节点：SOCKS5 / HTTP CONNECT，可带认证；一键检测出口 IP、延迟与近似测速
- 出口映射：每个映射独占一个宿主机端口，混合 SOCKS5 与 HTTP CONNECT，绑定多个节点轮询、拨号失败自动换下一个
- 客户端分发：令牌保护的 amd64 / arm64 二进制与安装脚本，支持轮换令牌

**客户端**
- 一键安装：下载二进制、拉取映射、交互选映射、写 systemd 服务
- `transparent`（默认）：接管本机新建 IPv4/IPv6 TCP 出站，HTTP(S)、apt、git、curl 等直接走映射
- `proxy`（回退）：不动路由与防火墙，只开 `127.0.0.1:18080` 本地 HTTP CONNECT 代理
- 支持 `--select` / `--mapping-host` 非交互配置、重配、模式切换与卸载

## 重要边界

<details>
<summary>展开：12 条限制与注意事项</summary>

1. **只接管 TCP 出站**：UDP、QUIC/HTTP3、ICMP 不走映射，仍从小鸡原网络直连。
2. **DNS 本地解析**：应用仍用小鸡自己的 DNS（UDP 53 不接管）；映射端校验目标时解析域名并固定公网 IP 再发往上游，降低 DNS 重绑定风险。
3. **不接管入站**：只对 `OUTPUT` 链中 `ct state new` 的新 TCP 流做 NAT 重定向，不改 `PREROUTING` / `INPUT`，SSH 等入站仍通过原 IP 访问。
4. **默认豁免**：私有/保留/回环/链路本地/多播地址、TCP 22、映射主机 IP、面板主机 IP 不进入代理。SSH 若监听非 22 端口，入站响应仍不受影响，但出站访问该端口会被代理。
5. **映射端口**：默认监听所有网卡，每映射独立随机密码。**必须用防火墙限制为仅小鸡/内网可访问**；映射本身是明文 SOCKS5/HTTP CONNECT，跨不可信网络请叠加 WireGuard / stunnel / TLS。
6. **生产必须 HTTPS**：`EGRESS_PUBLIC_URL=https://...` 并由反向代理终止 TLS；明文环境下安装命令不会生成（测试可设 `EGRESS_ALLOW_INSECURE=1`，此时令牌明文传输）。
7. **面板访问地址须与 `EGRESS_PUBLIC_URL` 一致**：登录与写操作校验 `Origin`（默认端口自动归一），用其它域名/IP 打开会被拒绝。
8. **启动安全**：透明模式启用 nft 前先探测映射端口，不可达则不改规则；只操作自己的 `inet egress_agent` 表，停止时先删规则；`ExecStopPost` 兜底 `--cleanup`。进程被 SIGKILL 或断电后规则可能残留（重启后内核清空）。
9. **无 kill-switch**：客户端停止、未启动或启动时映射不可达时，新 TCP 出站会回退直连；需要严格不泄漏请自行在应用层禁直连或配防火墙白名单。
10. **变更生效时机**：改动节点启用状态或切换映射不迁移已建立连接；删除映射会关闭端口并断开经该映射的连接；客户端换映射需先停服务。
11. **令牌撤销语义**：轮换令牌只挡住新的拉取/下载/重配，不会切断已配置客户端的映射数据面；要立即撤销请删除对应映射。
12. **不自带 UDP、按设备令牌、配额、审计与流量统计**：当前是单共享安装令牌、单管理员、进程内会话；映射创建后不能在线改端口/节点/密码，需删除重建。

</details>

## 安装

### 一键安装（推荐，预编译二进制）

```bash
sudo bash <(curl -fsSL https://raw.githubusercontent.com/kaoqy/out-manager/main/install.sh)
```

或在仓库内直接 `sudo ./install.sh`。会询问面板端口、管理员账号、密码、客户端可达 URL，也可用环境变量跳过：`EGRESS_PORT`、`EGRESS_ADMIN_USER`、`EGRESS_ADMIN_PASSWORD`、`EGRESS_PUBLIC_URL`。

二进制在 GitHub Release `v0.1.0`，安装前用仓库根目录 `SHA256SUMS` 校验。

### 从源码构建

```bash
chmod +x scripts/*.sh
./scripts/build.sh                 # 需要 Go 1.24+
sudo ./scripts/install-server.sh
```

产物：`dist/egress-manager`、`dist/egress-agent-linux-{amd64,arm64}`。

安装位置：

- 程序 `/opt/egress-manager/`，服务 `egress-manager.service`
- 环境变量 `/etc/egress-manager.env`（0600）
- 状态 `/var/lib/egress-manager/state.json`（0600，含上游凭据与映射密码，务必备份保护）

监听策略：填 `https://` 时面板只监听 `127.0.0.1`，需同机反代；填 `http://` 监听所有网卡并自动加 `EGRESS_ALLOW_INSECURE=1`，仅测试用。

### Docker Compose

```bash
cp .env.example .env
# 填 EGRESS_PUBLIC_URL / EGRESS_ADMIN_USER / EGRESS_ADMIN_PASSWORD_B64
printf '%s' 'your-long-password' | base64 | tr -d '\n'
docker compose up -d --build
```

`network_mode: host` 让映射端口直接落在宿主机；容器非 root、根文件系统只读，数据卷持久化 `state.json`。

## 使用

1. 用 `EGRESS_PUBLIC_URL` 打开面板登录
2. **上游节点** → 添加 `host:port`（可选认证）→ 检测 / 测速，看出口 IP、延迟、Mbps
3. **出口映射** → 建映射：名称、监听端口（留空自动 20000–29999）、勾选至少一个启用节点
4. **小鸡接入** → 复制安装命令，确认防火墙已放行映射端口
5. 小鸡执行命令，安装器列出映射等待选择，完成后服务自动启动

验证：

```bash
# 宿主机上验证映射本身
curl --proxy http://映射用户:映射密码@宿主机IP:20000 https://api.ipify.org
# 小鸡上（transparent 生效时所有新 TCP 出站默认经映射）
curl https://api.ipify.org
# 入站 SSH 仍用小鸡原 IP
```

## 客户端

安装命令形如：

```bash
curl -fsSL "https://egress.example.com/install-agent.sh" | sudo bash -s -- --server "https://egress.example.com" --token "..."
```

| 参数 / 环境变量 | 说明 |
|---|---|
| `--server <URL>` | 面板地址（协议+主机+可选端口） |
| `--token <TOKEN>` | 面板「小鸡接入」里的授权令牌 |
| `--mode transparent\|proxy` | 默认 `transparent` |
| `--select <mapping-id>` | 非交互选映射（也可 `EGRESS_MAPPING_ID`） |
| `--mapping-host <host>` | 覆盖映射主机名 |
| `--allow-insecure` | 允许明文 HTTP 安装（仅测试） |

非交互环境（无 `/dev/tty`）必须给 `--select`。

常用操作：

```bash
systemctl status egress-agent
journalctl -u egress-agent -f
# 换映射
sudo systemctl stop egress-agent
sudo /usr/local/lib/egress-agent/egress-agent --config /etc/egress-agent/config.json --configure-only
sudo systemctl start egress-agent
# 残留规则清理 / 卸载
sudo /usr/local/lib/egress-agent/egress-agent --cleanup
sudo ./scripts/uninstall-agent.sh
```

## 配置项

| 变量 | 适用 | 默认 | 说明 |
|---|---|---|---|
| `EGRESS_PORT` | 服务端 | `8080` | 面板端口 |
| `EGRESS_LISTEN` | 服务端 | `:<EGRESS_PORT>` | 面板监听地址 |
| `EGRESS_PUBLIC_URL` | 服务端 | 由请求 Host 推导 | 面板与安装命令用的外部 URL |
| `EGRESS_MAPPING_HOST` | 服务端/客户端 | 无 | 返回给小鸡的映射主机名或 IP |
| `EGRESS_MAP_BIND` | 服务端 | 空（全网卡） | 映射监听绑定 IP |
| `EGRESS_ADMIN_USER` | 服务端 | 无 | 首次初始化管理员账号 |
| `EGRESS_ADMIN_PASSWORD_B64` | 服务端 | 无 | 首次初始化密码（Base64） |
| `EGRESS_DATA` | 服务端 | `/var/lib/egress-manager/state.json` | 状态文件 |
| `EGRESS_AGENT_AMD64` / `ARM64` | 服务端 | 无 | 客户端二进制路径 |
| `EGRESS_ALLOW_INSECURE` | 服务端 | 未设置 | `1` 允许生成明文安装命令 |
| `EGRESS_MODE` | 客户端 | `transparent` | 运行模式 |
| `EGRESS_MAPPING_ID` | 客户端 | 无 | 非交互选映射 |

## API

管理员接口用会话 Cookie，写操作要求同源 `Origin`。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/api/health` | 健康检查 |
| `POST` | `/api/login` / `/api/logout` | 登录 / 退出 |
| `GET` | `/api/admin/summary` | 总览：节点、健康数、映射 |
| `GET/POST/PATCH/DELETE` | `/api/admin/nodes` | 节点增删改查；`POST /api/admin/nodes/test?id=` 检测测速 |
| `GET/POST/DELETE` | `/api/admin/mappings` | 映射列表 / 创建 / 删除 |
| `GET/POST` | `/api/admin/token` | 安装命令 / 轮换令牌 |
| `GET` | `/api/client/mappings` | 客户端拉映射（Bearer 令牌） |
| `GET` | `/install-agent.sh` | 客户端安装脚本 |
| `GET` | `/download/egress-agent-linux-{amd64,arm64}` | 客户端二进制（Bearer 令牌） |

## 安全模型

- 管理员密码 PBKDF2-HMAC-SHA256（120,000 轮）存 state；登录每源 IP 每分钟 10 次失败限制；会话为进程内随机令牌，HttpOnly / SameSite=Strict / 生产 Secure，12 小时过期
- 上游节点凭据只在服务端使用，管理 API 不回显；映射凭据按映射独立生成
- 客户端与映射服务端均拒绝私有/保留地址目标，服务端固定解析后的公网 IP 再发上游
- `state.json` 与客户端 `config.json` 均 0600

## 开发

```bash
go test ./...
go vet ./...
bash -n scripts/*.sh internal/web/static/install-agent.sh
```

## 许可

MIT
