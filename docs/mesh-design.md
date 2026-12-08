# doge mesh 设计：自研轻量 P2P + 对等多 agent

参考实现：[nicobailon/pi-subagents](https://github.com/nicobailon/pi-subagents)（单机 subagent 框架）、
[file-transfer-design.md](./file-transfer-design.md)（跨节点文件传输 `/doge/file/0.1` + `mesh_file`）

## 1. 目标

1. 自研轻量 P2P 层（只依赖 go-libp2p + kad-dht + mdns），不引入 edgevpn 全量依赖。
   DHT 第一阶段就上（可借鉴 edgevpn discovery 代码），不局限于局域网。
2. 双包：默认构建无网络（二进制不变），`-tags mesh` 启用网络能力。
3. 三个业务场景：节点间端口转发、agent 间消息协作、会话共享/同步。
   快照和订阅两种会话共享都做；订阅模式复用 web hub 逻辑后做。
4. **对等多 agent**：任意 doge 实例既可作主（派任务）又可作从（接受任务），
   非固定主从拓扑。参考 pi-subagents 的 subagent/intercom 模型，但把"子进程 fanout"
   换成"P2P stream"，把"固定主从"换成"对等 mesh"。
5. **agent 发现与能力感知**：节点间动态互相发现，并广播自己的环境、能力、可用工具/
   skills/MCP/model 等信息——类似增强版的 subagent 描述定义，方便任务派发时按能力路由。
6. **配置协作**：doge 可动态加载配置（auth/models/permission/skills/mcp），主 agent
   可协助配置协作侧（下发/同步 MCP、skills 等）。CLI 需增加配置命令和参数。
7. **工作目录隔离**：agent 可切换工作目录，且主侧可指定远端 agent 会话的工作目录，
   实现不同项目的隔离。

## 2. 总体架构

分层 + build tags 双包：

```
┌─────────────────────────────────────────────────────────┐
│  app/cmd/doge  (main.go, flag 解析, 运行模式)           │
│    + mesh.go       (无 tag) : mesh 子命令分发           │
│    + mesh_stub.go  (!mesh)  : newMesh()=nil 空实现      │
│    + mesh_mesh.go  (mesh)   : 构造 mesh + remote 工具   │
├─────────────────────────────────────────────────────────┤
│  app/internal/mesh                                      │
│    mesh.go       (无 tag)  : Mesh 接口 + 类型           │
│    envelope.go   (无 tag)  : 消息信封 + 协议类型        │
│    config.go     (无 tag)  : mesh.json 配置 + token     │
│    token.go      (无 tag)  : 网络令牌编解码             │
│    libp2p/       (mesh)     : libp2p 实现               │
│      node.go                : host、生命周期            │
│      discovery.go           : mDNS + DHT                │
│      stream.go              : /doge/* stream 协议、握手 │
│      forward.go             : 端口转发                  │
│      bridge.go              : 主侧（派任务/收结果）     │
│      remote_tool.go         : remote_agent 工具         │
│      agent_handler.go       : 从侧（接受任务/执行）     │
│      collab.go              : 会话共享/订阅             │
├─────────────────────────────────────────────────────────┤
│  harness  (core，无 P2P 依赖)                           │
│    AgentSession.ForkNew/ForkSession ← 已有，复用        │
│    AgentSessionOptions.Tools    ← 注入 remote_agent     │
│  agent  (AgentEvent ← 复用做事件流)                     │
│  app/internal/web    (Backend 模式 ← 会话共享参考)      │
└─────────────────────────────────────────────────────────┘
```

**核心原则**：`harness` 和 `agent` 永不 import libp2p。
mesh 层通过接口注入 core；core 只认接口和协议类型（envelope.go 无 tag）。

## 3. Mesh 层设计

### 3.1 接口（无 build tag，core 可见）

```go
// app/internal/mesh/mesh.go
type Mesh interface {
    Start(ctx context.Context) error
    Close() error

    ID() string                 // 本节点 PeerID
    Peers() []PeerInfo          // 已连接节点 + 能力声明
    Advertise(cap Capability)   // 广播本节点能力（如 "agent","forward:8080"）

    // 通信
    Send(peerID string, env Envelope) error
    Broadcast(env Envelope) error
    Subscribe(h EnvelopeHandler) (unsubscribe func())

    // 端口转发（独立子系，可单独重载，agent 可控）
    ForwardReload() error                                 // 重读 forwards 配置，重建监听/handler，不重启 host
    ForwardAdd(rule ForwardRule) error
    ForwardRemove(name string) error
    ForwardSetEnabled(name string, enabled bool) error    // 热启停单条
    ForwardList() []ForwardRule
}

type PeerInfo struct {
    ID      string
    Addrs   []string
    Caps    []Capability   // 该节点声明的能力
    Latency time.Duration
}

// ForwardRule 是一条端口转发规则（mesh.json forwards 的内存表示）。
type ForwardRule struct {
    Name    string `json:"name"`
    Mode    string `json:"mode"`    // "expose" | "listen"
    Local   string `json:"local"`  // expose: 要 dial 的本地服务（host:port 或 unix:///path）
    Bind    string `json:"bind"`   // listen: 绑定网卡（0.0.0.0/127.0.0.1/IP）
    Port    int    `json:"port"`   // listen: 监听端口
    Peer    string `json:"peer"`   // listen: 目标 peer ID
    Remote  string `json:"remote"` // listen: 对端 expose 的 service name
    Enabled bool   `json:"enabled"` // false=已停（热启停）
}
```

### 3.2 节点发现

- **局域网**：mDNS，service tag 从共享 token 派生，秒级发现。
- **公网**：DHT + rendezvous（rendezvous string 从 token 派生），第一阶段就上。
- **bootstrap 策略（三选一，`bootstrapPeers`）**：
  1. **默认公共 DHT**：`bootstrapPeers` 为空时用 libp2p 默认公网 bootstrap
     （可借鉴 edgevpn `pkg/discovery/dht.go`）——适合能直连公共基础设施的网络。
  2. **自建种子节点**（推荐，公共 DHT 不可达时的可靠替代）：任意**有公网 IP /
     固定 VPN IP** 的节点自身作为 bootstrap——它监听固定地址 + DHT `ModeServer`，
     其他节点把它加进 `bootstrapPeers` 后经它加入，形成**私有 DHT**，不依赖
     任何公共基础设施。bootstrap 节点无需特殊应用逻辑（它正常跑 mesh，别人连它）。
  3. **私有 VPN 内**：overlay 内一台固定 IP 节点作 bootstrap（配合
     `privateNetwork: true` 时兼容，bootstrap 同样持 PSK）。
- **bootstrap 地址嵌入 token（关键）**：`doge mesh new --bootstrap <multiaddr>...`
  把种子地址写进 token（网络级），新节点仅凭 token 就自动获得 bootstrap 列表——
  避免"先有地址才能加入"的鸡生蛋。token 结构见 §3.4。
- **动态感知**：节点上线/下线由 libp2p 连接通知驱动；定期重广播 profile 防止状态过期。

### 3.3 Agent 能力感知（AgentProfile）

每个节点广播一个 **AgentProfile**（类似 pi-subagents 的 `agents/*.md` 描述，但是对等、
动态、网络范围的）。主侧派任务前查 profile 选择目标；从侧据 profile 判断能否承接。

```go
// app/internal/mesh/envelope.go（无 tag，协议类型）
type AgentProfile struct {
    PeerID      string            `json:"peerId"`
    Name        string            `json:"name"`       // 人类可读名（可选）
    Roles       []string          `json:"roles"`      // 能力标签，如 "researcher","reviewer","general"
    Version     string            `json:"version"`     // doge 版本
    OS          string            `json:"os"`          // runtime.GOOS
    Arch        string            `json:"arch"`
    Model       string            `json:"model"`       // 当前默认 model spec
    Models      []string          `json:"models"`      // 可用 model 列表
    Tools       []string          `json:"tools"`       // 内置工具
    Skills      []string          `json:"skills"`      // 已加载 skill 名
    MCP         []MCPEndpoint     `json:"mcp"`         // 已配置 MCP server（名+工具数）
    Cwds        []string          `json:"cwds"`        // 可达项目工作目录（绝对路径或别名）
    Accepting   bool              `json:"accepting"`   // 是否接受远端任务
    Load        int               `json:"load"`        // 当前并发任务数 / 上限
    Tags        map[string]string `json:"tags"`        // 自由扩展标签
}
```

- **广播机制与握手时序**：节点间连接建立后**立即互推一次 profile**（握手），
  之后定期重推 + 变更时（skills/models/cwds 变化）即时重推 `MsgAdvertise`
  （payload=AgentProfile，小消息，逐已连 peer fan-out）。不依赖 pubsub。
  其它节点缓存到 `Peers()` 的 profile 字段，带时间戳防过期。
- **角色寻址**：peer ID 是唯一身份，role 是能力标识。派任务可按 peer ID 直连，
  或按 role 路由到任一声明该 role 且 `Accepting && Load < 上限` 的节点
  （就近/负载均衡，mesh 内自选）。两者都支持。
- **配置变更触发重广播**：skills/models/cwds 变更后立即重发 profile，保证远端看到最新能力。
- **依赖注意**：`MCP` 字段为**预留**——doge 目前尚无 MCP 支持（内置工具仅
  read/write/edit/bash/grep/find/ls/code）。profile 构建时 MCP 恒为空，待 doge
  MCP 支持立项后启用；配置协作（§4.5）首发也只下发 skills/models。

### 3.4 token 与准入分层

仿 edgevpn 但简化：一个 base64 编码的 JSON，含 `rendezvous`、`psk`、可选的
`bootstrapPeers`（种子节点地址列表，`doge mesh new --bootstrap ...` 生成时嵌入）。
`doge mesh new` 生成；`doge --mesh-token <tok>` 加入。存 `~/.doge/agent/mesh.json`。

**准入分层（两种部署模式，网络级二选一）**：

- **公网模式（默认）**：
  - **传输加密**：libp2p TLS/noise 自动完成，无需配置。**不用** libp2p 的
    `PrivateNetwork`（PSK conn protection）——公网 DHT bootstrap 不持你的 PSK，
    开了就连不上公网发现。
  - **发现隐匿**：`rendezvous` 从 token 派生（随机串），DHT 上不可猜测。
  - **mesh 准入（应用层）**：`psk` 用于节点互验与内容保护——连接建立后双方首条
    消息带 PSK 派生的 HMAC 互验；advertise/service 注册记录用 PSK 加密。
    未持 token 的节点即使在 DHT 上撞到 rendezvous，也过不了互验、读不了记录。
    这正是 edgevpn OTP 的做法（DHT record 加密），照抄。
- **私有/VPN 模式（可选配置，`privateNetwork: true`）**：节点都在受信 overlay
  组网下（Tailscale / ZeroTier / WireGuard / 企业内网，通过 VPN IP 互达），
  不需要公网 DHT bootstrap：
  - **传输层 PSK 准入**：启用 libp2p `PrivateNetwork`（PSK conn protection），
    传输层直接加密整条连接 + 拒绝未持 PSK 的节点（比应用层 HMAC 更底层、更全面）。
    PSK 从 token 的 `psk` 派生 32 字节（`HMAC-SHA256(psk, "libp2p-private-network")`）。
  - **发现**：mDNS（overlay 支持组播时）或 `bootstrapPeers`（VPN IP 列表）
    或 VPN 内 DHT（自建 bootstrap 也持 PSK，兼容）。
  - **约束**：同一 token 网络内**所有节点必须同模式**（PrivateNetwork 传输层
    协商是二元的，混用连不上）；这是网络级配置，写进 mesh.json，网络内一致。
  - 应用层 HMAC 互验仍保留（纵深防御；PrivateNetwork 下可视为冗余）。

三层各司其职：传输层（TLS 或 PrivateNetwork-PSK）管加密与传输准入，
rendezvous/mDNS 管可发现性，应用层 HMAC 管"谁是自己人"（公网模式下是唯一准入）。

### 3.5 端口转发（声明式配置，支持 unix socket、动态启停、指定 bind）

借鉴 edgevpn `services` 思路自研，但改为**声明式配置**。转发规则写在 `mesh.json`
的 `forwards` 里，启动时按配置建立；运行中可经 `doge mesh forward` 增删、
`enable/disable` **单条规则热启停**（关闭监听 / 注销 stream handler，不影响其它规则）。

**方向语义**：一条端到端转发由两端各配一条规则组成——提供方 `expose` + 访问方 `listen`。

- `expose`（本节点是服务提供方）：`local` = 本地要 dial 的服务地址
  （如 `127.0.0.1:8080`、`unix:///var/run/docker.sock`）；注册 service `name` +
  `/doge/forward/0.1` stream handler，远端连来时 dial `local` 双向 `io.Copy`。
  这是 outbound dial，不涉及 bind host。
- `listen`（本节点是访问入口）：`local` = 本地监听地址，`bind` 决定绑哪个网卡
  （`0.0.0.0`=对外所有网卡、`127.0.0.1`=仅本机、或具体 IP）；accept 后开
  `/doge/forward/0.1` stream 到 `peer` 的 `remote` service（expose 端注册的 name），双向 `io.Copy`。

举例（对照用户需求）：
- "A 的 8080 → 访问 B 的 8090 == A 的 8080"：A 配 `expose local=127.0.0.1:8080 name=svcA`；
  B 配 `listen local bind=0.0.0.0 port=8090 peer=A remote=svcA`。
- "A 把 B 的 8091 转发到本地 8081"：B 配 `expose local=127.0.0.1:8091 name=svcB`；
  A 配 `listen local bind=127.0.0.1 port=8081 peer=B remote=svcB`。
- 远端 docker：A 配 `expose local=unix:///var/run/docker.sock name=docker`；
  本地 B 配 `listen local bind=127.0.0.1 port=2375 peer=A remote=docker` →
  `docker -H 127.0.0.1:2375` 即操作远端 docker。

**unix socket**：`local` 支持 `unix:///path`（解析成 network=unix）。expose 可 dial
一个 unix socket 发布；listen 也可在本地建 unix socket 监听。unix↔TCP 桥接时
`io.Copy` 不关心网络层，天然互通。

**安全警告**：`expose unix:///var/run/docker.sock` 等价于把本机 root 级控制权交给
mesh 内所有持 token 节点（docker 可挂载宿主任意路径）。仅在与完全可信的节点组网时
使用；生产建议在 expose 端加 peer 白名单（只允许指定 peer 连该 service）。

**动态启停**：每条规则带 `enabled`（默认 true）。`forward disable <name>` 停掉
该规则的监听 / handler；`forward enable <name>` 重新建立。无需重启 mesh。

**单独重载**：forward 是独立子系，`ForwardReload` 只重读 `mesh.json` 的 `forwards`
重建监听/handler——不重启 mesh host、不断开已建立的 peer 连接、不影响 agent 协作层。
改完配置（CLI 改或 agent 改）调一次 reload 即生效。

**agent 可控**：除 CLI 外，提供 `mesh_forward` 工具（action=list/add/remove/
enable/disable/reload，参数同 ForwardRule），让 agent 在执行任务时自行管理转发。
例如"帮我把远端 docker 拉到本地"，agent 调 `mesh_forward add`（mode=listen,
peer=X, remote=docker, bind=127.0.0.1, port=2375）→ `reload` → 验证 →
`docker -H 127.0.0.1:2375 ...`，全程不需用户切终端。CLI 与工具走同一套 Forward API。

## 4. Agent 协作层设计

### 4.1 消息信封（无 tag，协议定义）

```go
// app/internal/mesh/envelope.go
type Envelope struct {
    ID       string          `json:"id"`        // UUID
    Type     MsgType         `json:"type"`      // 见下
    From     string          `json:"from"`      // 发送方 PeerID
    To       string          `json:"to"`        // 接收方 PeerID（空=广播）
    ReplyTo  string          `json:"replyTo"`   // 关联的请求 ID
    Payload  json.RawMessage `json:"payload"`
}

type MsgType string
const (
    MsgTask         MsgType = "task"          // 主→从：执行任务
    MsgResult       MsgType = "result"        // 从→主：任务结果
    MsgQuestion     MsgType = "question"      // 从→主：需要决策（≈contact_supervisor）
    MsgAnswer       MsgType = "answer"        // 主→从：回答
    MsgProgress     MsgType = "progress"      // 从→主：进展更新
    MsgSubscribe    MsgType = "subscribe"     // 主→从：订阅会话事件流
    MsgEvent        MsgType = "event"         // 从→主：会话事件（agent 事件流）
    MsgSessionSnap  MsgType = "session-snap"  // 会话快照（请求或推送）
    MsgAdvertise    MsgType = "advertise"     // 广播 AgentProfile
    MsgInterrupt    MsgType = "interrupt"     // 主→从：中断任务
    MsgConfigPush   MsgType = "config-push"   // 主→从：下发配置（skills/models 等）
    MsgConfigAck    MsgType = "config-ack"     // 从→主：配置应用结果
    MsgCwdList      MsgType = "cwd-list"      // 请求/响应：列远端可达工作目录
    MsgError        MsgType = "error"         // 通用拒绝/错误回执（ReplyTo 关联被拒消息）
)

// ErrorPayload 是 MsgError 的 payload：从侧拒任务（peer 不在白名单、cwd 非法、
// 过载）、config-push 被拒、service 不存在等，一律走此通道即时回执，主侧不等超时。
type ErrorPayload struct {
    Code    string `json:"code"`    // "denied" | "busy" | "bad-cwd" | "not-found" | ...
    Message string `json:"message"`
}

// TaskPayload 是 MsgTask 的 wire payload。
//
// 注意分层：只有上半部分小字段暴露给 LLM 的 remote_agent 工具参数；
// Snapshot 是 wire 字段，由工具实现自动从当前会话取并压缩，LLM 看不到也填不了
// （LLM 生成大段 base64 既不现实又会撑爆 context）。
type TaskPayload struct {
    Task    string   `json:"task"`          // 任务描述
    Context string   `json:"context"`        // "fresh"（默认）| "summary" | "fork"
    Model   string   `json:"model"`          // 可选 model hint
    Cwd     string   `json:"cwd"`            // 指定远端会话工作目录（别名或绝对路径）
    Roles   []string `json:"roles"`          // 角色提示（可选，影响从侧 system prompt）
    Timeout int      `json:"timeout"`        // 秒，0=从侧默认

    // —— wire 字段，工具实现自动填充，不进 LLM 工具参数 ——
    Snapshot []byte `json:"snapshot,omitempty"` // 见下"上下文模式"
}
```

**上下文模式（Context）**——LLM 只选模式，快照由工具实现带外准备：

- `fresh`：不带上下文，远端全新会话执行。Snapshot 为空。适合无状态任务。
- `summary`（默认推荐）：工具实现复用 doge 的 compaction 摘要能力，把当前会话
  压成一段摘要放进 Snapshot（几 KB，gzip）。平衡上下文与体积，适合多数派发。
- `fork`：传当前会话近 N 条消息列表（gzip + 截断到 token 上限，复用
  `KeepRecentTokens` 逻辑）。远端 `ForkSession` 加载。体积大，仅当远端确实需要
  完整对话历史时用。

**快照传输**：Snapshot 内联在 MsgTask frame（长度前缀），gzip 压缩（会话文本压缩率高）。
frame 分块读写，避免一次性驻留大 buffer。若未来快照超大（MB 级），可演进为
"task 先 negotiate，再开独立 `/doge/snapshot/0.1` stream 流式拉取"，但当前内联足矣。

所有消息走同一条 `/doge/agent/0.1` stream，JSON frame（长度前缀 + JSON）。
一条长连接 stream 承载一次会话的多轮交互（task → question/answer → progress → result）。
配置下发与能力广播可复用同 stream 或独立 `/doge/config/0.1` stream。

**Broadcast 语义**：libp2p stream 是点对点的，`To` 为空的"广播"**仅限小消息**
（advertise 等几 KB 内），实现为逐已连 peer fan-out；不引入 pubsub 依赖。
大消息（含 Snapshot 的 task）禁止广播，只能点对点。

**frame 编码备注**：`[]byte` 走 JSON 会 base64（gzip 后体积 ×1.33）。当前可接受；
若实测 snapshot 传输成为瓶颈，frame 层改为"长度前缀 + 类型 + JSON 头 + 原始字节体"
的二进制格式，Snapshot 不再 base64。

### 4.2 主侧（派任务）

主 agent 通过 `remote_agent` 工具派任务给远端节点：

```go
// app/internal/mesh/libp2p/remote_tool.go  (+build mesh)
// 工具名：remote_agent
// 参数（全是小数据，LLM 直接填；不暴露 Snapshot）：
//   peer     string   // 目标 PeerID；空则按 roles 路由
//   roles    []string // 角色标签，peer 为空时据此选目标
//   task     string   // 任务描述
//   context  string   // "fresh" | "summary"（默认）| "fork"
//   async    bool     // true=异步（立即返回 taskID，完成时回调），默认 false（同步阻塞）
//   model    string   // 可选 model hint
//   cwd      string   // 指定远端会话工作目录（别名或绝对路径，须在远端 profile.Cwds 内）
//   timeout  int      // 秒，0=从侧默认
// 行为：工具实现按 context 自动取/压缩会话快照 → 发 MsgTask（Envelope.ID=taskID）
//       → async=false：阻塞等 MsgResult 返回；async=true：立即返回"已派发 task=<id>"
//       （结果异步回调，见 §4.6）。LLM 不接触快照字节。
```

- 工具构造时注入 `Mesh` 句柄；由 `app/cmd/doge/mesh_mesh.go` 在 mesh 构建时追加到
  `AgentSessionOptions.Tools`（core 已支持 Tools override）。
- 派发前先查目标 `AgentProfile`：按 peer ID 直连，或按 role 选 `Accepting && Load<上限`
  的节点（peer ID 唯一寻址 + role 能力路由，两者都支持）。
- 工具 Execute 内部：开 stream → 发 task → 读循环
  （question→见下处理→answer；progress→更新工具进度；result→返回工具结果）。

**question 处理策略**：

> 原方案"注入 steering/followUp 流交用户回答"不可行：同步模式下工具 Execute 正
> 阻塞等 `MsgAnswer`，agent loop 正阻塞等工具返回，steering 只在 turn 边界被消费——
> 永远轮不到，死锁。answer 必须绕开 agent loop 的 turn 结构。

修正后的机制——工具 Execute 内部持一个 answer channel，回答经**旁路**写入：

- **有人在线**（`InteractiveCount() > 0`，见 §5——注意不是 `ConsumerCount()`，
  Web hub 是常驻订阅者但没有浏览器打开时不应算"人在线"）：question 经 session
  pub-sub 推给 TUI/Web 渲染成一条待答提示（体验同本地 ask），**用户回复直接写入
  answer channel**（不进对话流、不经 agent loop），工具拿到答案即回 `MsgAnswer`。
- **无人在线**（`InteractiveCount() == 0`）：工具内部用 `ModelRuntime` **独立调一次
  LLM** 自答（与 compaction `summarize` 同模式，不进主对话 transcript），答案回从侧。
- **超时**：question 带超时（默认 5 分钟），超时未答则回 `MsgError(timeout)`，
  从侧自行决策继续或中止任务。

异步模式（§4.6）下同理：bridge 的 question handler 走同一套旁路，不依赖 followUp。

### 4.3 从侧（接受任务）

```go
// app/internal/mesh/libp2p/agent_handler.go  (+build mesh)
// 注册 /doge/agent/0.1 stream handler：
//   1. 解析 Envelope，Type=task
//   2. 校验发送方在白名单内
//   3. 解析 TaskPayload.Cwd：
//      - 空 → 用本地默认 cwd
//      - 别名 → 解析到 profile.Cwds 对应绝对路径
//      - 绝对路径 → 必须在 profile.Cwds 白名单内，否则拒绝
//   4. 以该 cwd ForkNew() 一个独立 AgentSession（core 已支持 per-session cwd）
//   5. 异步执行 task，订阅 agent 事件
//   6. 运行中按需发 question/progress 给主
//   7. 完成后发 result（含 output、stats、artifacts 列表）
```

- 从侧需要"无人值守执行"能力：复用 doge 现有的 print mode agent loop（非交互）。
- **工作目录隔离**：`Cwd` 在 `AgentProfile.Cwds` 声明的可达目录内才被接受，
  实现不同项目隔离——从侧不暴露任意本地路径。Cwds 在 mesh.json 里显式声明（别名→路径），
  可由配置协作（§4.5）动态增减。**注意**：cwd 白名单只是入口校验，不是沙箱——
  真正的边界靠权限策略的路径约束（见 §8 远端任务分级）；bash 仍可 cd 到别处。
- 权限：任务在本地跑工具走**本地** permission.json；远端不可绕过。
  远端任务**默认只读工具集**（read/grep/find/ls），写/执行需独立开关（见 §8）。
  无人值守时 ask 默认 deny；接 `LLMApprover` 自动批准仅限分级允许的范围内。
- 并发：每个 task 一个 fork session，互不干扰；限制并发数（profile.Load 上限）。
- **超时与中断**：task 超时（Timeout 或从侧默认）→ 主侧发 `MsgInterrupt`；
  从侧收到后对 fork session 调 `Abort()` 并回 `MsgResult(aborted)`。主侧主动放弃
  （用户取消/agent Abort）同样发 interrupt。从侧过载/白名单外/cwd 非法则回
  `MsgError` 即时拒绝，主侧不等超时。
- **result 截断**：从侧 LLM 输出复用 doge 已有的 `MaxOutputBytes`（256KB）截断；
  超长时 result 附提示"输出已截断，可用 session-snap 拉取完整会话"，避免撑爆主侧 context。

### 4.4 会话共享/同步

两种模式都做：

1. **快照模式**（请求-响应，先做）：
   - B 发 `session-snap` 请求 A 的会话；A 回快照（消息列表 JSON）。
   - B 用 `ForkSession` 加载，或只读查看。适合异步、低频、解耦易测。

2. **订阅模式**（实时事件流，复用 web hub 逻辑后做）：
   - B 发 `subscribe` 订阅 A 的某会话；A 把事件逐条 `event` 消息推给 B。
   - 基于 §5 的 session pub-sub：A 侧只需 `sess.Subscribe(meshForwarder)`，
     forwarder 把 `agent.AgentEvent` 序列化成 `MsgEvent` 发给远端——
     和 TUI/Web 走同一条订阅路径，零特殊代码。
   - 事件序列化复用 `app/internal/web/hub.go` 已有逻辑（Web 控制台已做同样的事，
     只是走 WebSocket；这里换成 P2P stream）。
   - B 侧可渲染为只读视图，或 fork 成自己的会话介入。

订阅模式本质是"P2P 版的 web 控制台"——`web.Backend` 的事件广播从 WebSocket
换成 mesh stream，且因 §5 的模型，session 统一管理所有消费者（含 mesh 远端）。

**授权边界**：会话内容含代码与敏感上下文，**不是**同 token 就能拉。快照请求
（`session-snap`）与订阅（`subscribe`）都要求请求方 peer 在被请求方的
`shareSessions` 白名单内（mesh.json 配置，见 §7），否则回 `MsgError(denied)`。
从侧 fork 出的会话标记来源，默认不允许再向外二次共享（防转发泄露）。

### 4.5 配置协作（MCP / skills / models 下发）

doge 可动态加载配置（已有 `ReloadConfig` 读 auth/models/permission）。
mesh 上主侧可向从侧下发配置，使协作侧能力对齐。

```go
// ConfigPushPayload 是 MsgConfigPush 的 payload。
type ConfigPushPayload struct {
    Skills  []SkillDef    `json:"skills"`   // skill 名 + 内容（或 URL 由从侧拉取）
    Models  []ModelEntry  `json:"models"`    // model 定义（或 model 集合 URL）
    Files   map[string]string `json:"files"` // 受限白名单文件（见下），非任意路径
    Reload  bool          `json:"reload"`    // 应用后是否触发 ReloadConfig
}
```

- **Files 白名单（安全关键）**：`Files` 只允许写 `skills/`、`models.json`、
  `mcp.json`（MCP 支持上线后）四类路径；**显式拒绝** `permission.json`、
  `auth.json`、`mesh.json`、任意绝对路径——否则一条 config-push 就能改权限配置
  提权（配合远端任务构成完整攻击链）。越界路径整体拒绝并回 `MsgError(denied)`。
- **MCP 降级首发**：doge 尚无 MCP 支持（§3.3 依赖注意），首发只下发
  skills/models；`MCPEndpoint` 结构与 profile 的 MCP 字段一样预留，待 doge
  MCP 立项后启用。
- **从侧应用**：写文件到 `~/.doge/agent/`（白名单内），按 `Reload` 触发
  `ReloadConfig`，然后重发 `MsgAdvertise` 让网络看到新能力（skills 进 profile）。
- **信任边界**：`config-push` 受 `allowRemoteConfig` 开关 + `trustedPeers` 约束，
  默认 deny。下发的是声明式配置（server 地址、skill 内容），不是可执行代码。
- **CLI 触发**：用户可显式推送（`doge mesh config push`），也可让主 agent 在派任务
  前自动检测目标能力缺口并补齐（见 §7 CLI）。
- **skills 共享**：主侧的 skill 目录可打包下发给从侧，使从侧具备相同工具能力——
  解决"派任务给远端但远端没装该 skill"的问题。

### 4.6 异步长任务与回调

remote_agent 默认同步（阻塞等 MsgResult），但远端任务可能跑很久——同步会占住
主 agent 的工具槽。`async:true` 时走异步回调：

- **派发即返回**：bridge 发 MsgTask（Envelope.ID=taskID）后**立即返回**工具结果
  （"已派发给 <peer>，task=<id>，完成时通知"），主 agent 继续干别的。
- **in-flight 注册表**：主侧 bridge 维护 taskID → {peer, 任务摘要, 状态, progress, 派发时间}，
  带超时清理。LLM 可经 `remote_agent_status` 工具查"我有哪些在途任务、各自状态"，
  便于编排多个并发远端任务。
- **result 到达**：bridge 收到 MsgResult（ReplyTo=taskID）→ 查表 → 组成
  "远端任务 <id> 完成：<result>" 作为 **followUp 消息**注入主 agent
  （`Agent.FollowUp`，doge 已有），触发主 agent 下一轮处理。无需新队列。
  followUp 消息带结构化标记 `Details.kind=remote-task`（taskId/peer/status/session），
  web 据此渲染成**独立可折叠的远端任务卡片**（状态徽章 + 节点 + 任务号，
  默认收起），不再伪装成普通 USER 消息；LLM 仍读到原文文本。
- **async 看门狗（0.5.0 新增）**：主侧对每条 in-flight 任务挂
  `timeout + 2min 宽限` 的看门狗——从侧自身在 task 超时点会自 abort 并回
  `aborted`，宽限期是给"结果在途"的余量；超过仍无 result（连接断了 / 从侧
  进程挂 / 卡死），看门狗把注册表标为 `timeout` 并回发 `MsgInterrupt`，
  mesh 面板不再出现永久 running 的死任务。宽限期内迟到的真实 result 仍会
  覆盖标记并正常注入（不丢数据）。
- **progress 到达**：只更新注册表状态 + 经 session pub-sub 广播给 TUI/Web 消费者
  显示进度；**不注入 agent 对话**（避免刷屏）。
- **question 到达**（异步下）：走 **§4.2 的旁路机制**（有人在线→TUI/Web 渲染待答
  提示、用户回复直写 answer channel；无人在线→bridge 独立调 LLM 自答；超时→
  `MsgError(timeout)`）。**不走 followUp**——异步下主 agent 可能在跑别的 turn，
  followUp 排队会饿死等待答案的从侧。
- **UI 通知**：bridge 是 session 的一个 consumer（§5），result/progress
  到达时同时 fan-out 给 TUI/Web，UI 可弹"远端任务完成"通知。

这套模型与 pi-subagents 的 background runs + result-intercom 一致：派发即返回 job id，
结果异步经通道交付。doge 复用已有 followUp 队列做交付通道，不引入新队列、不阻塞 agent loop。

**断线与重启的状态迁移**：

- **in-flight 持久化**：注册表随派发/完成作为自定义 entry 追加到主侧的会话 JSONL
  （doge 本就是 append-only 日志）。主侧重启后从会话恢复 in-flight 列表。
- **孤儿 result**：重启后到达的 result 若 taskID 无主（会话已换），按 From+taskID
  报告"收到未知任务结果"并丢弃，不崩溃。
- **stream 断开重连**：消息靠 `From + Envelope.ID(UUID)` 配对，重连后旧 task 的
  result 经新 stream 到达仍能对上；bridge 重连后对新 peers 重发 profile 握手。
- **订阅自愈**：订阅方（§4.4）检测 stream 断开后指数退避重连并重新 `subscribe`；
  被订阅方对断线订阅自动清理。

## 5. 事件 pub-sub 与消费者模型

`AgentSession` 是唯一事件源，TUI / Web / mesh 远端都是对等消费者，session 知道
有几个消费者、各自是什么类型。

- `AgentSession.Subscribe(l SessionListener, kind ConsumerKind) (unsubscribe func(), setKind func(ConsumerKind))`：
  多消费者 fan-out，unsubscribe 幂等、按 entry 指针移除；`setKind` 允许消费者原地
  改类型（Web hub 没有浏览器连接时把自己降级为 headless）。
- `handleAgentEvent` 持久化后 fan-out 给所有 consumers；单个 consumer 返回 error
  不中断其它，只记日志。
- **consumer 类型**：`ConsumerInteractive`（TUI、有浏览器在线的 Web hub）与
  `ConsumerHeadless`（无浏览器在线的 hub、mesh forwarder、录制器）。
  `ConsumerCount()` 数全部消费者，`InteractiveCount()` 只数 interactive——question
  分流（§4.2）用后者：Web hub 常驻订阅但没有浏览器打开时不算"有人在线"，避免
  question 卡到超时。

mesh 的会话订阅因此退化为 `sess.Subscribe(meshForwarder, ConsumerHeadless)`，
与 TUI / Web 走同一条路径，无特殊代码。

## 6. 模块结构（build tags 文件树）

```
app/cmd/doge/
  main.go            # 无 tag：解析 flag，运行模式分派
  mesh.go            # 无 tag：mesh 子命令（new / join）
  mesh_stub.go       # +build !mesh：newMesh()=nil, remoteTools=nil
  mesh_mesh.go       # +build mesh：构造 libp2p Mesh，返回 remoteTools

app/internal/mesh/   # 以下均无 tag，默认构建也编译
  mesh.go            # Mesh 接口、PeerInfo、Capability 类型
  envelope.go        # Envelope、MsgType、payload、AgentProfile
  errors.go          # ErrMeshDisabled 等
  token.go           # 网络令牌生成/解析（base64 JSON：rendezvous + psk）
  config.go          # mesh.json 配置加载/保存 + token 绑定
  libp2p/            # +build mesh
    node.go          # libp2p host、Start/Close、Peers、Advertise
    discovery.go     # mDNS + DHT + rendezvous
    stream.go        # /doge/agent/0.1、/doge/forward/0.1 frame 读写 + 握手
    forward.go       # 端口转发：规则加载、unix/TCP 桥接、热启停
    forward_tool.go  # mesh_forward 工具
    crypto.go        # PSK 认证/加密（libp2p 已有 TLS，PSK 做准入）
    identity.go      # 节点身份密钥（mesh.json 旁 mesh-key）
    bridge.go        # RemoteBridge：主侧状态机（task↔result，question 旁路）
    remote_tool.go   # remote_agent AgentTool 定义
    status_tool.go   # remote_agent_status：查 in-flight 异步任务状态
    agent_handler.go # 从侧 stream handler + fork 执行 + cwd 白名单
    collab.go        # 协作层装配（Bridge + 会话快照/订阅）
    toolcall.go      # 远端工具直接调用 handler（并发上限/超时/trustedPeers）
    direct_tool.go   # remote_tool 工具：不经远端 LLM，直接调用节点级工具
    file.go          # 文件传输协议（上传/下载帧）
    file_tool.go     # 文件传输工具
    peers_tool.go    # mesh_peers 工具
```

## 7. 接入点

### CLI（仿 `--web` 体系，标准库 flag）

```
doge --mesh                              # 启动 mesh（加入 mesh.json 里的网络）
doge --mesh --mesh-token <tok>           # 用指定 token 加入
doge mesh new                            # 生成新网络 token（写 mesh.json）
doge mesh new --bootstrap /ip4/x.x.x.x/tcp/4001/p2p/<peerid>   # 种子节点地址嵌入 token
doge mesh peers                          # 列出已连接节点 + AgentProfile 概要
doge mesh profile [peer]                 # 看自己/指定节点的完整 AgentProfile

# 端口转发（声明式配置，动态启停；local 支持 unix:///path）
doge mesh forward add <name> --mode expose --local 127.0.0.1:8080        # 发布本地服务
doge mesh forward add <name> --mode expose --local unix:///var/run/docker.sock
doge mesh forward add <name> --mode listen --bind 0.0.0.0 --port 8090 --peer <id> --remote <svc>
doge mesh forward add <name> --mode listen --bind 127.0.0.1 --port 2375 --peer <id> --remote docker
doge mesh forward enable <name>          # 热启一条规则
doge mesh forward disable <name>         # 热停一条规则（关监听/注销 handler）
doge mesh forward list

# 工作目录隔离（声明从侧可达的项目目录）
doge mesh cwd add <alias> <absPath>      # 声明别名 → 绝对路径（写 mesh.json）
doge mesh cwd list                       # 列出已声明的工作目录
doge mesh cwd rm <alias>

# 配置协作（MCP/skills/models 下发与同步）
doge mesh config push <peer|--role X> --skills <dir|name> --mcp <def> --models <entry>
doge mesh config pull <peer>             # 拉取远端配置作为参考副本
doge mesh config ack                     # 查看待确认的下发
```

`--mesh` 与 `--web` 可共存（mesh 做传输，web 做本地 UI）。
`remote_agent` 工具参数也接受 `cwd`（别名/绝对路径）和 `roles`，LLM 派任务时
可指定远端工作目录与期望角色。

### 配置

`~/.doge/agent/mesh.json`：
```json
{
  "token": "<base64>",
  "name": "laptop-a",
  "roles": ["general", "researcher"],
  "allowRemoteTasks": true,
  "remoteTaskLevel": "readonly",
  "allowRemoteConfig": false,
  "trustedPeers": ["12D3Koo..."],
  "shareSessions": ["12D3Koo..."],
  "maxConcurrentTasks": 4,
  "bootstrapPeers": [],
  "privateNetwork": false,
  "cwds": {
    "projA": "/Users/devuser/workspace/projA",
    "projB": "/Users/devuser/workspace/projB"
  },
  "forwards": [
    {
      "name": "docker-daemon",
      "mode": "expose",
      "local": "unix:///var/run/docker.sock",
      "enabled": true
    },
    {
      "name": "remote-docker",
      "mode": "listen",
      "bind": "127.0.0.1",
      "port": 2375,
      "peer": "12D3Koo...",
      "remote": "docker-daemon",
      "enabled": true
    },
    {
      "name": "web",
      "mode": "expose",
      "local": "127.0.0.1:8080",
      "enabled": false
    }
  ]
}
```

- `cwds`：从侧愿意暴露的工作目录别名映射；`task.cwd` 必须命中此处（别名或值）。
- `bootstrapPeers`：种子节点地址列表（`/ip4/x.x.x.x/tcp/p/p2p/<id>`）。空 = 用
  libp2p 默认公共 DHT bootstrap；非空 = 自建种子（§3.2），公共 DHT 不可达时用它组私有 DHT。
- `privateNetwork`：false（默认，公网模式，PSK 走应用层 HMAC 互验）；
  true（私有/VPN 模式，启用 libp2p PrivateNetwork 传输层 PSK，节点须都在受信
  overlay 内且**网络内所有节点同模式**，见 §3.4）。
- `allowRemoteConfig`：是否接受 `config-push`，默认 false，显式开启后才受信任 peer 下发。
- `remoteTaskLevel`：远端任务权限分级（§8），`readonly`（默认）/ `write` / `full`。
- `shareSessions`：允许拉取/订阅本机会话的 peer 白名单（§4.4），空=谁都不许。
- `roles`：本节点声明的能力标签，写入 AgentProfile 供 role 路由。
- **热更新策略**：`forwards` 独立热重载（`ForwardReload`）；其余字段
  （trustedPeers/shareSessions/remoteTaskLevel 等）由 `doge mesh reload` 统一重读——
  只更新应用层状态，不重启 host、不断 peer 连接。
- `forwards`：端口转发规则，每条可热启停。
  - `expose`：`local` 是本地要 dial 的服务（`host:port` 或 `unix:///path`）；
  - `listen`：`bind`+`port` 是本地监听（`0.0.0.0` 对外 / `127.0.0.1` 仅本机 / 具体 IP），
    `peer`+`remote` 连到对端 expose 的 service；
  - `enabled`：`forward enable/disable` 改它，热启停单条规则。
  - 上例：本机把 docker.sock 暴露成 `docker-daemon`，另一节点 listen 到本地
    127.0.0.1:2375，`docker -H 127.0.0.1:2375` 即操作本机 docker。

### main.go 接线

`main.go`（无 tag）在构造 `AgentSessionOptions` 前调用：
```go
m, remoteTools := newMesh(opts)   // mesh_mesh.go / mesh_stub.go 提供
tools := tools.AllTools(ops)
if remoteTools != nil { tools = append(tools, remoteTools...) }
sess, _ := harness.NewAgentSession(...{Tools: tools}...)
```
mesh 启动后把从侧 handler 注册到 mesh 的 stream（`m.RegisterAgentHandler(...)`）。

## 8. 权限与信任

- **网络准入**：三层（§3.4）——libp2p TLS 传输加密、rendezvous 隐匿、PSK 应用层互验。
  未持 token 的节点过不了互验。
- **任务准入**：`allowRemoteTasks` 默认 false；开启后只接受 `trustedPeers` 的任务
  （或任意同 token 节点，按配置）。拒绝即时回 `MsgError(denied)`。
- **远端任务分级（修订新增）**：远端任务与本地会话**不共享**权限等级，
  由 `remoteTaskLevel` 控制（远端任务 = 不可信输入 + 无人值守，风险高于本地）：
  - `readonly`（默认）：只挂只读工具集（read/grep/find/ls）；
  - `write`：+ write/edit/code，仍无 bash；
  - `full`：全部工具 + 本地 permission.json，bash 高危仍走 ask（无人值守即 deny），
    `LLMApprover` 自动批准仅在此级可开，且建议只对 `trustedPeers` 开。
    **full 级还携带节点级 mesh 工具**（mesh_forward / mesh_peers /
    remote_agent_status，0.5.0 修复）：主侧可请从侧配置自己的转发或观察网格；
    readonly/write 级不带（转发会改动节点配置）。
  权限 decider 按 fork session 的 cwd 限定路径边界（permissions 已有 cwd 绑定能力），
  配合 `Cwds` 白名单形成"入口 + 边界"双层隔离。
- **远端 fork 拒装交互式 ask handler（0.6.0 加固）**：远端任务 fork 运行
  无人值守，权限契约 = 派发分级 + 本地 permission.json。因此 `AgentSession
  .SetPermissionAskHandler` 对 `Kind=remote` 会话直接拒绝——即使某 web 窗口
  正打开该 fork 观察（它只是观察者），也不会把 ask 变成"等那个浏览器弹窗
  回答"，避免 bash 命中 Ask 时整个远端任务卡到 ask 超时。无人值守自动判定
  （只读放行 / 高危拒绝）保持秒级。
- **数据边界**：fork 会话快照只含消息文本，不含本地文件；远端要读文件需走工具
  （受其本地权限约束）或端口转发。会话共享（快照/订阅）受 `shareSessions`
  白名单约束（§4.4），fork 出的会话不允许二次外发。
- **配置边界**：`config-push` 的 Files 走白名单（§4.5），permission/auth/mesh
  配置永不可被远端写入。
