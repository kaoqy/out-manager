# Egress Manager（服务器出口管理器）

一套自托管的出口管理方案：在宿主机（服务端）管理上游 HTTP CONNECT / SOCKS5 出口节点，创建多个**本地映射端口**（每个映射可包含多个出口）；在 Linux 小鸡上运行客户端，拉取可用映射、选择其一后，把本机**新建的 TCP 出站连接**经该映射转发，同时保留原 IP 的 SSH / 入站服务。

> 适用场景：你拥有或获准管理的服务器与自管小鸡。请勿用于绕过网络访问控制或未经授权的流量转发。

## 1. 架构

```text
                    ┌──────────────────────── 宿主机（服务端）────────────────────────┐
                    │  管理面板 + API   /api/*  (HTTPS，建议反代)                     │
                    │  状态文件 /var/lib/egress-manager/state.json (0600)             │
                    │                                                                 │
  管理员浏览器 ───▶ │ 上游节点池: node-1 (SOCKS5), node-2 (HTTP CONNECT), ...        │
                    │        │ 轮询 + 失败重试                                           │
                    │        ▼                                                        │
                    │ 出口映射 map-1 → 监听 0.0.0.0:20000 (SOCKS5/HTTP CONNECT + 认证) │
                    │ 出口映射 map-2 → 监听 0.0.0.0:20001 (另一个出口池)               │
                    └───────────────────────────▲─────────────────────────────────────┘
                                                │ 内网 SOCKS5（映射独立账号密码）
                                                │
                    ┌───────────────────────────┴──── 小鸡（Linux 客户端）────────────┐
                    │ egress-agent: 拉取映射 → 选择 → 保存 0600 配置 → systemd 服务  │
                    │ 透明 TCP 接管: nftables OUTPUT redirect (仅 ct state new)       │
                    │   → 本地代理读取 SO_ORIGINAL_DST → 经所选映射 → 上游出口        │
                    │ 入站 SSH / 已有连接：不经过代理，保留原 IP 入口                 │
                    └─────────────────────────────────────────────────────────────────┘
```

### 服务端功能

- 首次交互安装：询问面板端口、管理员账号、至少 12 位管理员密码（二次确认）、客户端可达的 HTTPS URL。
- 管理面板：总览、上游节点、出口映射、小鸡接入命令。
- 上游节点：SOCKS5 / HTTP CONNECT，多节点，支持认证；一键检测出口 IP、连接延迟与近似下载速度。
- 本地映射：每个映射在宿主机监听独立端口，支持 **SOCKS5（用户名/密码）与 HTTP CONNECT（Basic 认证）** 两种协议；背后绑定一个或多个上游节点。
- 流量调度：每条新连接按轮询选择节点，握手失败自动尝试下一个启用节点；已有连接不迁移；停用节点后不再被选用。
- 客户端分发：按令牌保护的客户端二进制下载（amd64 / arm64）、一键安装脚本、共享授权令牌轮换。

### 客户端功能

- 一键安装脚本（服务端页面展示）：下载二进制、拉取可用映射、交互选择映射编号、写入 systemd 服务。
- 默认 `transparent` 模式：接管本机新建的 IPv4/IPv6 TCP 出站连接，使 HTTP(S)、apt、git、curl、Node/Python 服务等普通 TCP 出站走所选映射。
- `proxy` 模式（可选的安全回退）：不修改路由或防火墙，仅在 `127.0.0.1:18080` 开一个本地 HTTP CONNECT 代理，供显式配置代理的应用使用。
- 支持非交互选择映射（`--select <映射ID>` / `EGRESS_MAPPING_ID`）、覆盖映射主机（`--mapping-host` / `EGRESS_MAPPING_HOST`）、重新配置、模式切换和卸载。

## 2. 重要边界（请先阅读）

1. **只接管 TCP 出站**：`transparent` 模式通过 nftables 重定向新建 TCP 连接。**UDP、QUIC/HTTP3、ICMP 不走映射**，仍从小鸡原网络直连（例如 HTTP/3、UDP 游戏/语音、DNS over UDP）。如果应用要求全部协议都走映射，当前 MVP 不满足；可考虑在应用层禁用 QUIC（如浏览器/curl 配置），但无法保证所有程序。
2. **DNS 在本地解析**：客户端的应用仍使用小鸡自己的 DNS（UDP 53 不接管）；映射服务端校验目标时会解析域名并把**公网 IP** 固定后发给上游节点，因此上游代理按 IP 连接（不利用上游做地理 DNS 解析，也减小 DNS 重绑定 SSRF 风险）。公网 DNS 的 TCP 53 会被接管；私有 DNS 地址因私网豁免而直连。
3. **不接管入站**：只对 `OUTPUT` 链中 `ct state new` 的新 TCP 流做 NAT 重定向，不修改 `PREROUTING` / `INPUT`，也不重写入站连接及其响应；因此 SSH 等入站服务仍通过小鸡原 IP 访问。已有连接在启用代理时不受影响。
4. **默认豁免**：私有/保留/回环/链路本地/多播地址、TCP 22 端口、启动时解析出的映射主机 IP、管理面板主机 IP 不会进入代理。若你的 SSH 监听在非 22 端口，入站响应仍不会被重定向，但**出站**访问其它机器的该端口会被代理；如需直连出站 SSH，请自行调整 nft 规则或使用 `proxy` 模式。
5. **映射在宿主机上的监听**：默认监听所有网卡（`EGRESS_MAP_BIND` 为空；可设为 `0.0.0.0`、`::` 或指定 IP），使用每个映射独立随机密码认证。**必须用防火墙限制映射端口仅小鸡/内网可访问，且不要暴露到公网**。映射端口是明文 SOCKS5/HTTP CONNECT（认证与流量未由本项目额外加密）；在不可信网络请叠加 WireGuard / stunnel / TLS 反代等。
6. **管理面板必须 HTTPS**：生产环境请配置 `EGRESS_PUBLIC_URL=https://...` 并由可信反向代理提供 TLS；未配置 HTTPS 时安装命令不会生成（测试环境可显式设 `EGRESS_ALLOW_INSECURE=1`，此时命令会带 `--allow-insecure`，令牌将明文传输）。
7. **管理面板访问地址须与 `EGRESS_PUBLIC_URL` 一致**：登录与写操作会校验 `Origin`（自动归一默认端口 443/80）。用其它域名/IP 打开面板会被拒绝；请始终使用配置的 URL。
8. **启动安全**：透明模式在启用 nftables 前会先探测映射端口是否可达，失败则不改规则；nft 表名固定为 `inet egress_agent`，只增删自己这张表。正常情况下停止服务会先删规则再关闭监听；systemd 还配置了 `ExecStopPost` 兜底清理。若进程被 `SIGKILL` 或断电，规则可能残留（重启后内核规则清空）；请保留云控制台/带外登录，必要时执行：
   ```bash
   sudo /usr/local/lib/egress-agent/egress-agent --cleanup
   ```
   映射服务端若在运行中宕机，透明模式下小鸡的新 TCP 出站会失败（不会自动回退直连），入站 SSH 不受影响；修复映射服务后恢复。**当前没有 kill-switch**：客户端服务停止、未启动或启动时探测映射不可达时，不会阻断流量，新 TCP 出站会直接走小鸡原网络；如需严格不泄漏，请结合应用层禁直连或防火墙白名单自行设计（注意保留管理与入站 SSH）。
9. **已建立连接 / 变更生效时机**：修改节点启用状态或切换客户端映射不会迁移已建立连接；删除映射会关闭监听端口并主动关闭经该映射的现有连接（可用于立即撤销）；客户端重新选择映射需先停服务再配置。
10. **令牌撤销语义**：管理端令牌用于“拉取映射列表、下载二进制、重新配置”。**轮换令牌不会切断已配置客户端的映射数据面**（它们保存了映射端口与映射密码）；要立即撤销某个映射的使用，请删除该映射（端口关闭、现有连接终止、转发停止）。然后重新创建映射并重配客户端。
11. **无 UDP、无按设备令牌、无配额/审计**：当前为单共享安装令牌、单管理员、进程内会话（重启后重新登录）；没有连接数/带宽限制、流量统计或审计日志。生产使用请限制管理入口并监控资源。
12. **映射不可在线编辑**：映射创建后不能修改端口、认证信息或节点列表；需要删除后重新创建（旧客户端需重新选择映射）。节点本身可停用/启用，停用后新连接不再选用该节点。

## 3. 环境要求

- 服务端：Linux（systemd）或 Docker；运行只需系统 CA 证书（HTTPS 出站检测）。预编译二进制见 GitHub Release，安装不需要 Go；如需自行编译则要 Go 1.24+。
- HTTPS 证书：客户端与管理端使用 Go 默认 TLS 校验，`EGRESS_PUBLIC_URL` 的证书必须被小鸡系统信任（公共 CA 或已安装到系统信任库的私有 CA）；不支持跳过校验。
- 客户端：Linux + systemd + curl；`transparent` 模式还需 `nft`（nftables，内核支持 inet NAT，建议 Linux 5.2+）；支持 amd64 / arm64。`proxy` 模式无需 nft。
- 网络：小鸡能访问管理面板 URL **以及**宿主机映射端口（默认 20000–29999，按映射实际端口放行）；宿主机能访问上游代理及 `api.ipify.org`、`speed.cloudflare.com`（测速）；防火墙仅放行小鸡/内网到映射端口。
- 映射主机名：默认取 `EGRESS_PUBLIC_URL` 的 hostname（未配置时取请求 Host）。若映射端口位于另一台主机/域名，请服务端设置 `EGRESS_MAPPING_HOST`，或安装时 `--mapping-host`，客户端重配时也可用 `EGRESS_MAPPING_HOST`。支持 IPv6 字面量（如 `2001:db8::10`）。

## 4. 构建、安装与部署

### 4.1 一键安装（预编译二进制，推荐）

预编译二进制在 GitHub Release `v0.1.0` 里：`egress-manager`（linux amd64）、`egress-agent-linux-amd64`、`egress-agent-linux-arm64`，安装不需要 Go 工具链。

在宿主机上（root）：

```bash
sudo ./install.sh
```

或者在线一键安装（安装脚本从 GitHub 仓库读取，预编译二进制从 GitHub Release 下载，安装前用 `SHA256SUMS` 校验）：

```bash
sudo bash <(curl -fsSL https://raw.githubusercontent.com/kaoqy/out-manager/main/install.sh)
```

安装脚本交互询问：面板端口、管理员账号、管理员密码（≥12 位，二次确认）、客户端可达 URL。
也可以用环境变量跳过提问：`EGRESS_PORT`、`EGRESS_ADMIN_USER`、`EGRESS_ADMIN_PASSWORD`、`EGRESS_PUBLIC_URL`。

> 二进制 SHA256 见仓库根目录 `SHA256SUMS`；需要重新编译时运行 `./scripts/build.sh`。

### 4.2 源码构建 + systemd（可选）

```bash
chmod +x scripts/*.sh
./scripts/build.sh
sudo ./scripts/install-server.sh
```

构建产物在 `dist/`：`egress-manager`、`egress-agent-linux-amd64`、`egress-agent-linux-arm64`。

`install-server.sh` 交互询问（服务端首次初始化时同样会校验密码至少 12 位）：

1. 管理面板监听端口（默认 8080）
2. 管理员账号（字母/数字/`_.@-`，最长 64）
3. 管理员密码（至少 12 位，二次确认）
4. 客户端可达的 URL（如 `https://egress.example.com`，不能带路径/查询/特殊字符）

安装位置：

- 程序：`/opt/egress-manager/bin/egress-manager`、`/opt/egress-manager/egress-agent-linux-*`
- 服务：`/etc/systemd/system/egress-manager.service`
- 敏感环境变量：`/etc/egress-manager.env`（0600，仅首次写入 Base64 密码）
- 状态：`/var/lib/egress-manager/state.json`（0600，包含上游凭据、映射密码，**请备份并保护**）

面板监听策略：
- 填写 `https://...` 时，安装脚本默认让面板只监听 `127.0.0.1:<端口>`，避免明文管理端口暴露。你需要在同一台宿主机上配置 HTTPS 反向代理（Nginx/Caddy 等），把 `EGRESS_PUBLIC_URL` 转发到 `http://127.0.0.1:<端口>`（本项目的同源校验以 `EGRESS_PUBLIC_URL` 为准，反代可自行处理 Host 头；请勿改写 `Origin`）。反代在其它主机时，把 unit 中 `EGRESS_LISTEN` 改成内网可达地址并限制防火墙。
- 填写 `http://...` 仅用于测试：面板监听 `0.0.0.0:<端口>`，unit 自动附带 `EGRESS_ALLOW_INSECURE=1`，安装命令会带 `--allow-insecure`；请勿用于生产。

> 面板必须通过 `EGRESS_PUBLIC_URL` 访问（默认端口 80/443 会自动归一），否则同源校验会拒绝登录。反向代理需将 `/`、`/api/`、`/static/`、`/install-agent.sh`、`/download/` 转发到同一后端；`/api/client/mappings` 等由客户端直接请求同一 URL。

已有 `state.json` 时，重新运行安装脚本只会更新程序与 systemd 配置，不会修改管理员账号/密码（仍需输入一个非空账号用于 unit 环境变量，stored 账号优先）。重装会先停止正在运行的服务再替换二进制（避免 ETXTBSY，并让客户端先清理 nft 规则）；若更新失败，可修复后执行 `systemctl start egress-manager` / `egress-agent`。若忘记管理员密码，目前需要停止服务后备份并移除 `state.json` 重新初始化（会丢失节点/映射配置）或手动编辑哈希；没有内置改密页面。

### 4.3 Docker Compose（可选）

```bash
cp .env.example .env
# 编辑 .env：EGRESS_PUBLIC_URL、EGRESS_ADMIN_USER、EGRESS_ADMIN_PASSWORD_B64
printf '%s' 'your-long-password' | base64 | tr -d '\n'   # 填入 EGRESS_ADMIN_PASSWORD_B64
docker compose up -d --build
```

- 使用 `network_mode: host`，映射端口直接监听在宿主机上，便于小鸡访问；面板默认只监听宿主机 `127.0.0.1:8080`，请在本机放 HTTPS 反代对外提供 `EGRESS_PUBLIC_URL`（若反代在其它主机，可将 `EGRESS_LISTEN` 改为 `:8080` 并限制防火墙）。
- 容器内以非 root 用户 `egress` 运行，根文件系统只读，数据卷 `egress-data` 持久化 `state.json`。
- 多架构构建：`TARGETARCH` 自动匹配宿主机架构构建 manager；同时构建 amd64/arm64 两个客户端供下载。
- 健康检查：`GET /api/health` 返回 `{"ok":true,...}`。

### 4.4 HTTPS 反向代理示例

Caddy（自动证书，最简单）：

```caddyfile
egress.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Nginx（证书路径按实际修改）：

```nginx
server {
    listen 443 ssl http2;
    server_name egress.example.com;
    ssl_certificate     /etc/letsencrypt/live/egress.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/egress.example.com/privkey.pem;
    client_max_body_size 2m;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
    }
}
```

防火墙只放通：`443/tcp`（管理反代）、SSH 管理端口、以及映射端口仅给小鸡内网（例如 `ufw allow from 10.0.0.0/8 to any port 20000:20099 proto tcp`）。**不要把映射端口直接暴露给公网**。

### 4.5 面板使用流程

1. 用配置的 `EGRESS_PUBLIC_URL` 打开面板并登录。
2. **上游节点** → 添加 SOCKS5 / HTTP CONNECT 节点（地址只写 `host:port`，可选认证）→ 点击“检测 / 测速”。检测结果：出口 IP、延迟、近似 Mbps；测速单独失败时仍保留可用出口 IP，并标注“测速失败”。
3. **出口映射** → 创建映射：名称、宿主机监听端口（留空自动分配 20000–29999）、至少一个启用节点。创建成功后映射卡片会显示宿主机监听端口、代理用户名/密码和节点池。
4. **小鸡接入** → 复制安装命令；确保防火墙已放行映射端口给目标小鸡/内网。
5. 在小鸡执行安装命令；安装器列出可用映射，输入编号选择；完成后服务自动启动。
6. 验证：
   ```bash
   # 在映射宿主机上验证映射本身（端口/账号见映射卡片）
   curl --proxy http://映射用户:映射密码@宿主机IP:20000 https://api.ipify.org
   # 在小鸡上（transparent 已生效时，所有新 TCP 出站默认经映射）
   curl https://api.ipify.org
   # 入站 SSH 仍使用小鸡原 IP；在外部执行：
   ssh root@小鸡原IP
   ```
   若小鸡地图不在同一内网、端口未放通，安装时能拉取映射列表但连接会失败；请检查安全组/防火墙和 `EGRESS_MAPPING_HOST`。

## 5. 客户端安装器与运行模式

### 5.1 安装命令与选项

面板显示的命令形如：

```bash
curl -fsSL "https://egress.example.com/install-agent.sh" | sudo bash -s -- --server "https://egress.example.com" --token "..."
```

安装器参数：

| 参数 / 环境变量 | 说明 |
|---|---|
| `--server <URL>` | 管理面板地址（仅协议+主机+可选端口；生产必须 HTTPS） |
| `--token <TOKEN>` | 面板“小鸡接入”中的授权令牌 |
| `--mode transparent\|proxy` | 默认 `transparent`；也可用 `EGRESS_MODE` |
| `--select <mapping-id>` | 非交互选择映射；也可用 `EGRESS_MAPPING_ID`。已有配置时传入会重新拉取并覆盖映射配置 |
| `--mapping-host <host>` | 覆盖服务端返回的映射主机；也可用 `EGRESS_MAPPING_HOST` |
| `--allow-insecure` | 仅测试环境：允许 HTTP 下载/配置；也可用 `EGRESS_ALLOW_INSECURE=1` |
| `--help` | 显示用法 |

> `curl | sudo bash` 时环境变量不会自动传给 sudo 子 shell；需要环境变量时请先下载脚本（或用 `sudo -E` 并保证环境变量导出），或直接使用参数（如 `--select`、`--mode proxy`）。下面示例：
> ```bash
> curl -fsSL "https://egress.example.com/install-agent.sh" -o /tmp/install-agent.sh
> sudo bash /tmp/install-agent.sh --server "https://egress.example.com" --token "..." --select map-1 --mode proxy
> ```

非交互环境（无 `/dev/tty`）必须提供 `--select` 或 `EGRESS_MAPPING_ID`，否则配置步骤报错并不会启动服务。

安装器会：
- 校验参数、root、systemd、curl、架构、nft（仅 transparent）；
- 若已有 `egress-agent.service` 正在运行，先停止它（触发旧 nft 规则清理）再替换二进制；
- 下载对应架构客户端到 `/usr/local/lib/egress-agent/egress-agent`；
- 若不存在配置或传入 `--select`：运行 `egress-agent --configure-only`，拉取映射并在终端交互选择（或按 ID 选择），写入 `/etc/egress-agent/config.json`（0600）；
- 写入 `/etc/systemd/system/egress-agent.service` 并 `enable --now`；启动失败时打印状态和日志并以非零退出。

### 5.2 透明模式（默认）

- 本机监听：`127.0.0.1:<随机端口>`，仅回环；同时尝试 `[::1]:<随机端口>`（IPv6 不可用时跳过并告警）。
- nftables 仅创建 `inet egress_agent` 表及 `output` NAT 链（`priority dstnat`）：
  - 私有/保留/回环/链路本地/多播地址 `return`；
  - `tcp dport 22 return`；
  - 解析出的映射主机 IP、管理面板主机 IP `return`；
  - 其余 `ct state new` 的 IPv4/IPv6 TCP 重定向到本机监听端口。
- 本地代理用 `SO_ORIGINAL_DST` / `IP6T_SO_ORIGINAL_DST` 读取原始目标，再用**映射 SOCKS5**（用户名/密码）连到宿主机映射端口。映射主机名在启动时解析一次，数据面固定使用探测可达的那个解析 IP，该 IP 同时被 nft 豁免，避免 DNS 变化造成回环；若映射 IP 变更，请重启客户端服务。
- 若 IPv6 本地监听无法创建（系统禁用 IPv6），会记录告警，**IPv6 TCP 出站不会被代理**；IPv4 仍正常接管。
- 映射宿主机对目标再次校验（仅公网目标）并固定 IP，再轮询/失败重试上游节点。
- 停止时先删 nft 表，再关监听；`ExecStopPost` 执行 `egress-agent --cleanup` 作为兜底。

**入站保护说明**：只有本机新产生的、匹配 `ct state new` 的 TCP 输出流会被重定向。小鸡上监听的服务（SSH/Web 等）的 SYN-ACK 与后续响应属于已有入站 conntrack 流，不是 `new`；不经过 NAT 重定向，也不需要修改 `PREROUTING`。因此外部仍可通过原 IP 访问入站服务。

**故障与回退**：
- 透明模式启动前会 TCP 探测映射端口；不可达则拒绝安装规则并退出（systemd 会重试）。
- 若映射端口在运行中不可达，新 TCP 出站失败（超时/拒绝），入站 SSH 仍可用；用带外/控制台修复映射服务或 `systemctl stop egress-agent`（会清规则，新出站恢复直连）。
- 残留规则清理：`sudo /usr/local/lib/egress-agent/egress-agent --cleanup`；不要删除非 `egress_agent` 的其它 nft 表。
- 某些系统/容器缺少 `NET_ADMIN`、未装 nft 或内核过旧会导致透明模式不可用；可改用 `proxy` 模式。

### 5.3 代理模式（不使用 nftables）

```bash
# 重新运行安装器并指定 --mode proxy（已有配置可保留或加 --select 重选）
sudo bash /tmp/install-agent.sh --server "https://egress.example.com" --token "..." --mode proxy
```

- 仅监听 `127.0.0.1:18080`（可用 `--listen` 修改，只允许回环地址），提供 **HTTP CONNECT 代理**（不是 SOCKS 代理、也不处理 absolute-URI 的普通 HTTP 代理请求），转发到所选映射的 SOCKS5 端口。
- 不创建/修改 nftables 或路由，不影响任何未显式配置代理的程序。
- HTTPS 请求及支持 CONNECT 的客户端可直接使用；纯 `http://` 目标请使用 SOCKS5 或 `curl --proxytunnel` 强制 CONNECT。
- 使用示例：
  ```bash
  curl --proxy http://127.0.0.1:18080 https://api.ipify.org
  export HTTPS_PROXY=http://127.0.0.1:18080 HTTP_PROXY=http://127.0.0.1:18080
  ```

### 5.4 切换映射、模式、日志与卸载

```bash
systemctl status egress-agent
journalctl -u egress-agent -f

# 切换映射（透明模式会先清 nft 规则）
sudo systemctl stop egress-agent
sudo /usr/local/lib/egress-agent/egress-agent --config /etc/egress-agent/config.json --configure-only
sudo systemctl start egress-agent

# 查看当前配置（含敏感凭据，注意权限）
sudo cat /etc/egress-agent/config.json

# 卸载客户端（停止服务会清理本项目 nft 表）
sudo ./scripts/uninstall-agent.sh
```

服务端：

```bash
systemctl status egress-manager
journalctl -u egress-manager -f
sudo ./scripts/uninstall-server.sh   # 保留 /var/lib/egress-manager/state.json；删除数据请手动处理
```

## 6. 配置项

| 变量 | 适用 | 默认 | 说明 |
|---|---|---|---|
| `EGRESS_PORT` | 服务端 | `8080` | 面板监听端口 |
| `EGRESS_LISTEN` | 服务端 | `:<EGRESS_PORT>` | 面板监听地址；可设 `127.0.0.1:8080` 配合反代 |
| `EGRESS_PUBLIC_URL` | 服务端 | 无（由请求 Host 推导） | 面板与安装命令使用的外部 URL；生产必须 HTTPS；与浏览器访问 Origin 一致 |
| `EGRESS_MAPPING_HOST` | 服务端/客户端 | 无 | 返回/覆盖给小鸡的映射主机名或 IP（不带端口/协议） |
| `EGRESS_MAP_BIND` | 服务端 | 空（所有网卡） | 映射监听绑定 IP，如 `0.0.0.0`、`::`、`10.0.0.2` |
| `EGRESS_ADMIN_USER` | 服务端 | 无 | 首次初始化的管理员账号（已有 state 时仅作 unit 非空检查） |
| `EGRESS_ADMIN_PASSWORD_B64` | 服务端 | 无 | 首次初始化的管理员密码 Base64；也可用 `EGRESS_ADMIN_PASSWORD`（不推荐，易进入环境排查） |
| `EGRESS_DATA` | 服务端 | `/var/lib/egress-manager/state.json` | 状态文件路径 |
| `EGRESS_AGENT_AMD64` / `EGRESS_AGENT_ARM64` | 服务端 | 无 | 客户端二进制路径（安装脚本自动设置） |
| `EGRESS_ALLOW_INSECURE` | 服务端 | 未设置 | `1` 时允许生成明文 HTTP 安装命令（仅测试） |
| `EGRESS_MODE` / `--mode` | 客户端 | `transparent` | 运行模式 |
| `EGRESS_MAPPING_ID` / `--select` | 客户端 | 无 | 非交互选择映射 |
| `EGRESS_MAPPING_HOST` / `--mapping-host` | 客户端 | 无 | 覆盖映射主机 |
| `EGRESS_ALLOW_INSECURE=1` / `--allow-insecure` | 客户端安装器 | 关闭 | 允许明文 HTTP 安装（仅测试） |

## 7. 安全模型与运维要点

- **管理员认证**：PBKDF2-HMAC-SHA256（随机盐，120,000 轮）存于 state；登录有每源 IP 每分钟 10 次失败限制；会话为进程内随机令牌，HttpOnly / SameSite=Strict / 生产 Secure，12 小时过期；写操作与登录要求同源 `Origin`。
- **凭据隔离**：上游节点用户名/密码只在服务端 state 与拨号时使用，管理 API 不返回；映射用户名/密码用于映射端口认证，会在管理面板展示并返回给持有安装令牌的客户端。安装令牌仅用于映射发现、二进制下载与重配，数据面使用映射自身凭据。
- **传输安全**：面板/TLS 保护安装令牌与映射凭据的分发（必须 HTTPS）；映射端口为明文的 SOCKS5/HTTP CONNECT；上游节点协议本身可能也是明文。请只在受信内网开放映射端口；跨公网请叠加加密隧道。HTTPS 目标内容由应用层 TLS 端到端保护，但 SNI/目标 IP/映射认证信息在映射段可见。
- **目标限制**：客户端与映射服务端均拒绝私有/保留地址目标；服务端固定解析后的公网 IP 再发往上游，降低 DNS 重绑定 SSRF。服务端仍应配置出站防火墙 ACL；不要把映射开放给不可信用户（可被用作公网出口）。
- **状态文件**：`state.json` 与客户端 `config.json` 均为 0600；包含上游凭据、映射密码、安装令牌、管理员哈希。备份与访问需谨慎；`/etc/egress-manager.env` 0600。
- **管理入口暴露面**：建议用防火墙限制面板端口仅管理网段，或把 `EGRESS_LISTEN` 改为 `127.0.0.1` 后经 HTTPS 反代。反代后登录限流按直连源 IP（通常是反代 127.0.0.1）计数；如需精细化请调整反代或扩展实现。
- **依赖外部服务**：节点检测访问 `https://api.ipify.org` 与 `https://speed.cloudflare.com/__down?bytes=1048576`；它们的可用性与隐私政策自行评估。检测失败不会自动禁用节点。
- **无自动健康熔断**：节点仅在启用/停用层面控制；轮询按连接进行，失败时尝试下一个启用节点。如某节点故障率高，请手动停用。

## 8. 测试与验证

仓库包含单元/集成测试（标准库 `testing`，无第三方依赖）：

```bash
go test ./...
go vet ./...
bash -n scripts/*.sh internal/web/static/install-agent.sh
```

测试覆盖要点：
- `internal/core`：节点/映射输入校验、公网目标限制与私有网段拦截、状态持久化与 0600、映射端口自动分配与冲突、删除引用保护、令牌轮换、SOCKS5（含认证）与 HTTP CONNECT 握手、错密/拒绝场景、中继半关闭。
- `internal/mapping`：HTTP 407 认证、SOCKS5 方法协商、错误密码、BIND 拒绝、私网目标拒绝、Basic 认证解析。
- `internal/web`：登录与同源/默认端口归一、Secure Cookie、凭据不回显、映射生命周期（真实监听端口创建/删除）、客户端映射发现、下载与令牌鉴权、安装命令 HTTPS/明文策略、安全响应头。
- `cmd/egress-agent`：配置读写 0600、映射选择、代理模式通过本地 HTTP CONNECT 经映射 SOCKS5 转发、私网拒绝、防火墙脚本规则生成、回环监听限制。

本次交付时的实际验证环境为受限 iPadOS 沙箱（无本地 Go 工具链、无 Linux 内核），因此：
- 用官方 Go Playground 编译服务完成了全部包与测试的编译和 `go vet` 检查（全部通过）；
- 以内存/`net.Pipe`/文件系统和 `httptest` 方式运行了核心、映射、Web 安全、代理处理器与客户端配置/防火墙脚本等 70+ 项行为检查（全部通过）；真实 TCP 监听类测试（`go test` 中涉及本地 TCP/SOCKS 服务端的用例）仅通过编译检查，需在 Linux 上执行 `go test ./...` 实跑；
- 安装脚本通过 mock 命令在沙箱中进行了 40+ 项流程验证（参数校验、交互输入、密码编码、单元文件生成、已有配置保留、失败处理）；
- 管理面板通过真实浏览器（WebKit）+ 本地 Mock API 完成登录、错误提示、节点添加/检测、映射创建、节点停用、删除保护、安装命令复制、令牌轮换、退出/重登等交互与截图验证，并修复了异步表单重置问题；
- **未在当前环境运行真实 Linux nftables / 透明代理数据面**。上线前请务必在一次性 Linux 测试机验证：nft 规则语法与加载、`SO_ORIGINAL_DST` 读取、IPv4/IPv6 出站、入站 SSH 保持、映射故障时恢复、以及 `systemctl stop` / `--cleanup` 清理。

## 9. API 摘要

管理员接口使用会话 Cookie；写操作要求同源 `Origin`。

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/api/health` | 健康检查 |
| `POST` | `/api/login` | 管理员登录（JSON：username/password） |
| `POST` | `/api/logout` | 退出 |
| `GET` | `/api/admin/summary` | 总览：节点、健康数、映射 |
| `GET/POST/PATCH/DELETE` | `/api/admin/nodes` | 节点列表/添加/启停/删除；`POST /api/admin/nodes/test?id=` 检测与测速 |
| `GET/POST/DELETE` | `/api/admin/mappings` | 映射列表/创建/删除（创建 JSON：name, port, node_ids） |
| `GET/POST` | `/api/admin/token` | 获取安装命令 / 轮换客户端令牌 |
| `GET` | `/api/client/mappings` | 客户端拉取映射（Bearer 安装令牌）；返回 `host/port/username/password/node_count` |
| `GET` | `/install-agent.sh` | 安装脚本 |
| `GET` | `/download/egress-agent-linux-amd64\|arm64` | 客户端二进制（Bearer 安装令牌） |

映射数据面：在宿主机映射端口上使用 **SOCKS5**（RFC 1928 CONNECT + RFC 1929 用户/密码）或 **HTTP CONNECT**（Basic 代理认证）。

## 10. 后续可扩展

- UDP / QUIC 支持（SOCKS5 UDP ASSOCIATE + TPROXY 或 TUN 模式）。
- 映射端口 TLS 包装 / 客户端到宿主机加密隧道。
- 每设备独立令牌、注册/吊销、审计与流量统计；映射凭据轮换。
- 管理面板修改映射节点/端口、改密页面；更多健康检查与自动熔断权重。
- 使用数据库/外部密钥管理替代单 JSON 文件；多管理员与 RBAC。
- 自动化 Linux 集成测试（网络命名空间 + nftables）。
