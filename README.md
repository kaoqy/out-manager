# Egress Manager（服务器出口管理器）· v0.1.1

自托管的服务器出口管理平台：在宿主机管理上游 SOCKS5 / HTTP CONNECT 出口，开出带认证的本地映射端口；小鸡装客户端后，**新建 TCP 出站自动走所选出口**，SSH 等入站仍走原 IP。

```bash
# 服务端一键安装（预编译二进制，不需要 Go）
sudo bash <(curl -fsSL https://raw.githubusercontent.com/kaoqy/out-manager/main/install.sh)
```

## 截图

| 总览：一键安装命令 | 上游节点 |
| --- | --- |
| ![总览](https://raw.githubusercontent.com/kaoqy/out-manager/main/docs/screenshots/overview.svg) | ![上游节点](https://raw.githubusercontent.com/kaoqy/out-manager/main/docs/screenshots/nodes.svg) |

| 出口映射（含默认出口） | 客户端 |
| --- | --- |
| ![出口映射](https://raw.githubusercontent.com/kaoqy/out-manager/main/docs/screenshots/mappings.svg) | ![客户端](https://raw.githubusercontent.com/kaoqy/out-manager/main/docs/screenshots/clients.svg) |

## v0.1.1 更新

- 服务端安装只问**端口、管理员账号、密码**，默认允许 HTTP 访问；安装后自动探测**内网 IP**（如 10.91.0.1），登录首页直接给出内网地址的**一键安装命令**
- 出口映射默认只在内网地址监听，并拒绝非内网/回环来源的连接
- 客户端安装时自动向服务端**注册**，后台「客户端」页显示主机名、来源 IP、架构、模式、当前出口、版本、最近上报
- 出口映射可设**默认出口**；客户端安装时可回车选默认，或输入数字选其它出口
- 客户端启用时自动备份当前网络配置到 `/var/lib/egress-agent/backup/`；新增 **`ck`** 交互菜单命令：数字选出口，`0` 回滚直连
- 管理面板界面重做：总览置顶一键安装命令、默认出口条、客户端页
- 修复：`install-agent.sh` URL 正则、SOCKS5 映射测试、若干文案

## 功能

**服务端**
- 交互安装：端口、管理员账号、≥12 位密码；HTTP 直接可用
- 管理面板：总览（一键安装命令）/ 上游节点 / 出口映射 / 客户端
- 上游节点：SOCKS5 / HTTP CONNECT，可带认证；一键检测出口 IP、延迟与近似测速
- 出口映射：每个映射独占一个宿主机端口（默认绑定内网 IP），混合 SOCKS5 与 HTTP CONNECT，多节点轮询、失败自动切换；可设默认出口
- 客户端分发：令牌保护的 amd64 / arm64 二进制与安装脚本

**客户端**
- 一键安装：下载客户端 → 拉取出口 → 交互选出口（或默认）→ 注册到面板 → 写 systemd
- `transparent`（默认）：nftables 接管本机新建 IPv4/IPv6 TCP 出站
- `proxy`（回退）：不动路由，只开 `127.0.0.1:18080` 本地 HTTP CONNECT 代理
- `ck`：交互式切换出口 / 回滚直连

## 架构

```text
宿主机（服务端）
  管理面板 + API  /api/*      状态 /var/lib/egress-manager/state.json (0600)
  上游节点池  node-1 (SOCKS5) / node-2 (HTTP CONNECT) / ...
       │ 轮询 + 失败重试
       ▼
  出口映射 map-1 → 10.x.x.x:20000（SOCKS5 / HTTP CONNECT + 认证）
       ▲
       │ 内网 SOCKS5（映射独立账号密码）
小鸡（Linux 客户端）
  egress-agent → 注册 / 拉取出口 / 选出口 → 备份网络配置 → nftables OUTPUT redirect
    → SO_ORIGINAL_DST → 经映射 → 上游出口
  ck：交互切换出口或回滚直连
```

## 安装

### 服务端（宿主机）

```bash
sudo bash <(curl -fsSL https://raw.githubusercontent.com/kaoqy/out-manager/main/install.sh)
```

会询问：面板监听端口（默认 8080）、管理员账号、管理员密码（≥12 位，二次确认）。
安装后打开 `http://<服务器IP>:<端口>`，**登录首页直接显示一键安装命令**（内网 IP 自动探测，也可用 `EGRESS_INTERNAL_IP` 指定）。也可用环境变量跳过提问：`EGRESS_PORT`、`EGRESS_ADMIN_USER`、`EGRESS_ADMIN_PASSWORD`。

状态文件：`/var/lib/egress-manager/state.json`（0600，含上游凭据、映射密码、客户端记录，请备份）。

### 客户端（小鸡）

从面板首页复制安装命令，在小鸡上以 root 执行。安装器会：
1. 下载对应架构客户端到 `/usr/local/lib/egress-agent/egress-agent`
2. 拉取可用出口并列出：输入编号选择，**直接回车用默认出口**（非交互环境用 `--select <ID>`）
3. 注册到服务端（后台「客户端」页可见）
4. 自动备份当前网络配置到 `/var/lib/egress-agent/backup/original.json`（及 resolv.conf）
5. 安装 systemd 服务 `egress-agent`，启用 transparent 规则；写入 `/usr/local/bin/ck`

参数：`--server`、`--token`、`--mode transparent|proxy`、`--select <出口ID|名称|default>`、`--mapping-host`、`--allow-insecure`。

## ck 命令

```bash
ck            # 交互菜单：列出出口，输入数字切换；0 回滚直连
ck list       # 列出可用出口（* 为当前，[默认] 为默认出口）
ck use <出口> # 切到指定出口（ID、名称或 default）
ck rollback   # 停止并禁用 egress-agent，清理 nft 规则，恢复直连
ck status     # 查看服务状态、当前出口、备份位置
```

## 重要边界

<details>
<summary>展开：限制与注意事项</summary>

1. **只接管 TCP 出站**：UDP、QUIC/HTTP3、ICMP 不走映射，仍从小鸡原网络直连。
2. **DNS 本地解析**：应用仍用小鸡自己的 DNS（UDP 53 不接管）；映射端校验目标时解析域名并固定公网 IP 再发往上游。
3. **不接管入站**：只对 `OUTPUT` 链中 `ct state new` 的新 TCP 流做 NAT 重定向，SSH 等入站仍通过原 IP 访问。
4. **默认豁免**：私有/保留/回环/链路本地/多播地址、TCP 22、映射主机 IP、面板主机 IP 不进入代理。
5. **映射端口**：默认只监听内网 IP，且只接受回环/私有来源；每映射独立随机密码。映射本身是明文 SOCKS5/HTTP CONNECT，跨不可信网络请叠加 WireGuard / stunnel / TLS。
6. **面板默认 HTTP**：v0.1.1 起安装默认允许 HTTP（测试/内网友好）；生产建议加 HTTPS 反向代理并设 `EGRESS_PUBLIC_URL=https://...`。
7. **面板访问地址与 `Origin`**：登录与写操作校验 `Origin`（请求 Host、内网地址或 `EGRESS_PUBLIC_URL` 均可）。
8. **启动安全**：透明模式启用 nft 前先探测映射端口，不可达则不改规则；停止时先删规则，`ExecStopPost` 兜底 `--cleanup`。
9. **无 kill-switch**：客户端停止或映射不可达时，新 TCP 出站会回退直连。
10. **令牌撤销语义**：轮换令牌只挡住新的拉取/下载/重配，不切断已配置客户端的数据面；要立即撤销请删除对应映射。
11. **网络配置备份**：首次成功启用 transparent 时把当时的 `ip route` / `ip rule` / `nft list ruleset` / `resolv.conf` 存到 `/var/lib/egress-agent/backup/original.json`；`ck rollback` 停止代理并清理规则（不改 DNS）。
12. **单管理员、进程内会话、无配额/审计/流量统计**；映射创建后不能在线改端口/节点/密码，需删除重建。

</details>

## 配置项

| 变量 | 适用 | 默认 | 说明 |
|---|---|---|---|
| `EGRESS_PORT` | 服务端 | `8080` | 面板端口 |
| `EGRESS_LISTEN` | 服务端 | `:<EGRESS_PORT>` | 面板监听地址 |
| `EGRESS_PUBLIC_URL` | 服务端 | 空 | 显式对外 URL；留空时用请求 Host / 内网 IP |
| `EGRESS_INTERNAL_IP` | 服务端 | 自动探测 | 内网 IP（安装命令与映射主机用） |
| `EGRESS_MAPPING_HOST` | 服务端/客户端 | 内网 IP | 返回给小鸡的映射主机名或 IP |
| `EGRESS_MAP_BIND` | 服务端 | 内网 IP | 映射监听绑定 IP |
| `EGRESS_ADMIN_USER` | 服务端 | 无 | 首次初始化管理员账号 |
| `EGRESS_ADMIN_PASSWORD_B64` | 服务端 | 无 | 首次初始化密码（Base64） |
| `EGRESS_ALLOW_INSECURE` | 服务端 | 未设置 | `1` 允许生成 HTTP 安装命令（新安装脚本默认设 1） |
| `EGRESS_DATA` | 服务端 | `/var/lib/egress-manager/state.json` | 状态文件 |
| `EGRESS_AGENT_AMD64` / `ARM64` | 服务端 | 无 | 客户端二进制路径 |
| `EGRESS_MODE` | 客户端 | `transparent` | 运行模式 |
| `EGRESS_MAPPING_ID` | 客户端 | 无 | 非交互选出口 |

## API

管理员接口用会话 Cookie，写操作要求同源 `Origin`；客户端接口用 Bearer 安装令牌。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/api/health` | 健康检查（含 version） |
| `POST` | `/api/login` / `/api/logout` | 登录 / 退出 |
| `GET` | `/api/admin/summary` | 总览：节点、映射、客户端、默认出口、版本 |
| `GET/POST/PATCH/DELETE` | `/api/admin/nodes` | 节点增删改查；`POST /api/admin/nodes/test?id=` 检测测速 |
| `GET/POST/DELETE` | `/api/admin/mappings` | 映射列表 / 创建 / 删除 |
| `POST` | `/api/admin/mappings/default` | 设置默认出口 `{"id":"map-1"}` |
| `GET/DELETE` | `/api/admin/clients` | 客户端列表 / 删除 |
| `GET/POST` | `/api/admin/token` | 安装命令 / 轮换令牌 |
| `GET` | `/api/client/mappings` | 客户端拉映射（含 `default` 标记） |
| `POST` | `/api/client/register` | 客户端注册上报 |
| `GET` | `/install-agent.sh` | 客户端安装脚本 |
| `GET` | `/download/egress-agent-linux-{amd64,arm64}` | 客户端二进制（Bearer 令牌） |

## 安全模型

- 管理员密码 PBKDF2-HMAC-SHA256（120,000 轮）存 state；登录每源 IP 每分钟 10 次失败限制；会话为进程内随机令牌，HttpOnly / SameSite=Strict，12 小时过期
- 上游节点凭据只在服务端使用，管理 API 不回显；映射凭据按映射独立生成
- 客户端与映射服务端均拒绝私有/保留地址目标（映射端口反过来只允许内网来源）
- `state.json` 与客户端 `config.json` 均 0600

## 开发

```bash
go test ./...
go vet ./...
bash -n scripts/*.sh internal/web/static/install-agent.sh
```

## 许可

MIT
