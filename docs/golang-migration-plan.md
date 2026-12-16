# KamaClaude Python → Go 迁移计划

> 状态：实施中（P0/P1 `bebdad9`、P2 `12e1e22`、P3 `da14dba`+`7c1c5d8`、P4 `007a365`+`02d621c`、P5（MCP+技能+Agent+子Agent+任务）已完成；git 已初始化、分支 `main`）· 初稿日期：2026-12-10 · 最近更新：2026-12-16
> 源项目：`../KamaClaude`（Python，只读参照）· 目标项目：本仓库 `kamago`（Go，全新代码）
> 源基线指纹：`src/` 下 85 个 `.py` 文件共 7228 行；测试函数 268 个（unit 257 + integration 11；目录内全部 `.py` 为 unit 38 + integration 6，含 `__init__.py`，真实测试模块为 37 + 5）；版本号 `0.0.1`（`../KamaClaude/src/kama_claude/__init__.py:1`）。源项目不是 git 仓库，基线以文件内容为准，已于 2026-12-11 复测一致。

---

## 1. 目标与非目标

### 1.1 目标

1. 用 Go 重新实现 KamaClaude 的全部运行时行为，产出三个可执行程序：
   - `kama-core`：守护进程（daemon），TCP JSON-RPC 2.0 / NDJSON 服务（默认 `127.0.0.1:7437`）；
   - `kama`：命令行工具（debug 性质）：`ping / chat / run / core start|stop|status / trace`；
   - `kama-tui`：终端界面（Textual 的 Go 等价实现），是主要前端。
2. **线协议完全兼容**：Go 版 `kama-core` 能被现有 Python 客户端（`kama` CLI、`kama-tui`、`trace_permission_flow.py` 式脚本）原样驱动；Python 版 `kama-core` 也能被 Go 版客户端驱动。验收手段是第 10 节的跨版本互通矩阵。
3. **配置与数据文件兼容**：同一份 `~/.kama/config.toml`、`.kama/config.toml`、`.env`、`~/.kama/policy.toml`、会话目录（`~/.kama/sessions/<sid>/` 下的 `meta.json`、`thread.jsonl`、`notes.md`、`runs/<run_id>/events.jsonl`、`.tasks/task_*.json`）、`.kama/skills/`、`.kama/agents/`、trace 文件（`~/.kama/traces/daemon.jsonl`）均可被两个版本互读。
4. 单个静态二进制、无 Python 运行时依赖；`CGO_ENABLED=0` 交叉编译 Windows / Linux / macOS。

### 1.2 非目标

- 不做功能扩展：`llm.router` 的 `rule_based` / `cost_budget` 策略、MCP 的远程新传输、会话重启重hydrate 等未实现或半实现能力，只按源行为移植（改进项单列在第 12 节决策表，经确认后另行排期）。
- 不迁移 Python 开发工具链（ruff / mypy / Hatch）；Go 侧用 `gofmt + go vet + go test` 替代（见第 9 节）。
- 不保留在线 Python 桥接进程：Go 版是完整替换，不是「Python 包一层 Go」。

### 1.3 兼容性总原则（贯穿全案）

- **语义兼容优先，字节尽量贴近**：JSON 字段名、类型、默认值、错误码、事件 `type` 字符串、文件格式逐字对齐；字段顺序按 Python pydantic 输出顺序定义 Go 结构体；时间戳格式模拟 Python `datetime.now(UTC).isoformat()`（微秒、含 `+00:00` 后缀），见第 4.5 节。
- **已知怪癖先复刻、后决策**：源代码中有多处「bug 级行为」（只拦 `..` 不拦绝对路径、截断参数读不到配置、重启后会话丢失等）。一律先原样移植并用测试锁住，在第 12 节逐项标注「复刻」或「修复」，未经确认不在迁移中途悄悄改行为。
- **协议以代码为准**：`../KamaClaude/src/kama_claude/core/bus/commands.py` 与 `events.py` 是唯一事实源。`WIRE_PROTOCOL.md` 由 `scripts/gen_protocol_doc.py` 生成且其导入子集落后于代码（缺 `PermissionRespond`、`SessionCompact` 命令与 7 个事件类），不可作为移植依据。本计划已于 2026-12-11 对照源码修订 §4.1 等处与此前版本的偏差，后续如再发现文档与代码冲突，一律以代码为准并同步修订本文件；P0 抓取的 `testdata/golden/` 是信封与字段形状的可执行事实源。

## 2. 源项目架构速览（移植输入）

双进程本地 Agent 系统：

```
┌─────────────┐   TCP 127.0.0.1:7437     ┌──────────────────────┐
│ kama-tui    │── NDJSON JSON-RPC 2.0 ─▶│ kama-core (daemon)   │
│ kama (CLI)  │◀── event push（kind） ──│  ├─ EventBus（进程内）│
└─────────────┘                          │  ├─ AgentLoop × N    │
   仅 debug 性质                         │  ├─ SessionManager   │
                                        │  ├─ PermissionManager│
                                        │  ├─ MCP clients      │
                                        │  └─ Anthropic API ──▶ api.anthropic.com
                                        └──────────────────────┘
```

关键模块（路径以 `../KamaClaude/src/kama_claude/` 为前缀）：

| 子系统 | Python 位置 | 职责 |
|---|---|---|
| 守护进程装配 | `core/app.py:209-292` `CoreApp.run()` | 按固定顺序装配依赖、注册 9 个 RPC 方法、信号等待与关闭 |
| 线协议类型 | `core/bus/commands.py`、`core/bus/events.py`、`core/bus/envelope.py` | 9 个命令 / 24 个事件的 pydantic 判别联合 + JSON-RPC 信封 |
| 传输层 | `core/transport/socket_server.py`、`socket_client.py`、`ipc_broadcaster.py` | NDJSON 服务/客户端、订阅广播、事件回放 |
| 事件总线 | `core/events/bus.py`、`core/events/writer.py` | 进程内顺序分发；`events.jsonl` 逐条落盘 |
| Agent 主循环 | `core/loop.py`、`core/runner.py`、`core/context.py` | plan→act→observe 循环、单次 run 装配、执行上下文与 system prompt 组装 |
| LLM | `core/llm/base.py`、`types.py`、`provider.py`；trace 装饰器在 `core/trace/provider.py` | Provider 协议、Anthropic 流式客户端、双断点 prompt caching、trace 装饰器 |
| 工具 | `core/tools/base.py`、`registry.py`、`invocation.py`、`builtin/*.py` | 工具基类/注册表/统一调用管线（校验→权限→限时→重试）、9 个内置工具 |
| 权限 | `core/permissions/policy.py`、`manager.py`、`storage.py`、`errors.py` | 四层静态策略 + 六层运行时审批、持久化 allow/deny 表 |
| 上下文压缩 | `core/compact/compactor.py`、`budget.py` | 六段式摘要提示词、工具结果截断 |
| 会话 | `core/session/model.py`、`store.py`、`manager.py` | 会话/消息落盘、忙碌锁、技能斜杠命令分发 |
| 记忆/任务 | `core/memory/loader.py`、`core/task/model.py`、`manager.py` | 三层上下文文件读取、按 run 隔离的任务文件 |
| MCP | `core/mcp/client.py`、`server.py`、`tool.py` | stdio/TCP JSON-RPC 客户端、`server__tool` 命名包装 |
| Agent/技能 | `core/agents/loader.py`、`core/subagent/tool.py`、`core/skills/loader.py` | 配置文件型子 agent、spawn_agent/agent_result、技能加载与 `$ARGUMENTS` 渲染 |
| 追踪 | `core/trace/record.py`、`writer.py` | 结构化 JSONL 追踪记录、异步队列写入 |
| 前端 | `cli/main.py` + `cli/commands/*.py`、`tui/app.py`（1061 行） | argparse 命令组与 Textual 单屏应用 |

## 3. 目标架构与技术选型

### 3.1 仓库布局

单 Go module（建议 module 名 `kama`，待确认；也可用 `github.com/<owner>/kamago`），三个命令入口共享 `internal/`：

```
kamago/
├── go.mod / go.sum
├── Makefile                  # build / test / lint / integration / verify（对应源 Makefile 语义）
├── cmd/
│   ├── kama-core/main.go     # 对应 python -m kama_claude.core
│   ├── kama/main.go          # 对应 kama 入口（pyproject.toml:22-25）
│   └── kama-tui/main.go      # 对应 kama-tui 入口
├── internal/
│   ├── config/               # core/config.py
│   ├── protocol/             # core/bus/{commands,events,envelope}.py（纯数据类型 + 编解码）
│   ├── eventbus/             # core/events/bus.py + writer.py
│   ├── transport/            # core/transport/{socket_server,socket_client,ipc_broadcaster}.py
│   ├── llm/                  # core/llm/{base,types,provider}.py（trace 装饰器在 core/trace/provider.py）
│   ├── agent/                # core/{loop,runner,context}.py + app 装配（见 3.3 注）
│   ├── tools/                # core/tools/{base,registry,invocation}.py
│   ├── builtin/              # core/tools/builtin/*.py
│   ├── permission/           # core/permissions/*.py
│   ├── compact/              # core/compact/*.py
│   ├── session/              # core/session/*.py
│   ├── memory/               # core/memory/loader.py
│   ├── task/                 # core/task/*.py
│   ├── mcp/                  # core/mcp/*.py
│   ├── agents/               # core/agents/loader.py（builtin TOML 以 embed 嵌入）
│   ├── subagent/             # core/subagent/{tool,registry}.py
│   ├── skills/               # core/skills/loader.py（builtin *.md 以 embed 嵌入）
│   ├── trace/                # core/trace/*.py
│   ├── cli/                  # cli/{main,commands/*.py}
│   └── tui/                  # tui/app.py
├── assets/builtin/           # 从源仓库原样拷贝：skills/*.md、agents/builtin/*.toml（内容兼容，不改写）
├── testdata/                 # golden 夹具：协议信封、配置语料、转录事件流（见第 7 节）
├── interop/                  # 跨版本互通脚本（Python 客户端探针，可选，见第 10 节）
└── docs/
    ├── golang-migration-plan.md   # 本文件
    └── wire-protocol.md           # 由 Go 生成器从 protocol 类型生成（替代 gen_protocol_doc.py）
```

注：Python `core/app.py` 同时是依赖装配根与 RPC handler 集合。Go 侧拆为 `internal/agent`（loop/runner/context，纯执行逻辑）+ `internal/app`（装配与 handler，包名 `app`）两层，避免 transport 反向依赖 agent。

### 3.2 关键接口（P0 冻结，并行开发的契约面）

```go
// internal/llm：对应 llm/base.py 的 Protocol（bus/run_id/step/system 改为显式参数）
type Provider interface {
    Chat(ctx context.Context, req ChatRequest) (*Response, error)
}
type ChatRequest struct {
    Messages    []Message        // Content 为 json.RawMessage 保序保真（thinking 签名原样回传）
    ToolSchemas []ToolSchema
    Bus         *eventbus.Bus    // 发布 llm.token / llm.usage / llm.model_selected
    RunID       string
    Step        int
    System      string
}

// internal/tools：对应 tools/base.py 的 BaseTool（async invoke → (ctx, params)）
type Tool interface {
    Name() string
    Description() string
    InputSchema() json.RawMessage   // Anthropic input_schema 原样
    DecodeParams(raw json.RawMessage) (any, error) // 替代 pydantic params_model 校验（见 5.3）
    Invoke(ctx context.Context, params any) (toolres.Result, error)
}
```

其余契约：`eventbus.Bus` 的 `Publish(ctx, Event)` 顺序语义、`transport.Server.Register(method, handler)`、`session.Manager` / `Runner.RunAndCapture(...)` 签名在 P0 写成接口与空实现（fake），各工作包据此并行开发（见第 11 节）。

### 3.3 第三方依赖（保持最小面，全部可经 goproxy.cn 拉取）

本机已验证 `go version go1.27.4 windows/amd64`、`GOPROXY=https://goproxy.cn,direct`。

| 能力 | 选型 | 理由 / 对应源行为 |
|---|---|---|
| TOML 解析 | `github.com/pelletier/go-toml/v2` 解码到 `map[string]any` 后手写逐节校验 | 严格未知键检查、`mcp.servers` 跨文件 append 等语义必须手控，结构体直接映射无法表达（见第 6 节） |
| `.env` 加载 | `github.com/joho/godotenv`（`Load` 不覆盖已有环境变量） | 对应 `load_dotenv(".env", override=False)`，且必须在读取 `KAMA_CONFIG` 之前执行 |
| Anthropic 客户端 | **手写 stdlib `net/http` + SSE 解析**（P0 做 1 天 spike 与官方 SDK 对比后定案） | 需精确控制：仅首次尝试发 `llm.token`、双 cache_control 断点、重试只重试传输错误、max_tokens=8192 硬编码。手写可逐条对齐并用假服务器测试；官方 SDK（`anthropic-sdk-go`）迭代快、抽象层可能改变错误分类 |
| 结构化日志 | stdlib `log/slog` + 自定义 handler；轮转用 `gopkg.in/natefinch/lumberjack.v2` | 对应 RotatingFileHandler 10MiB×5；文本格式 `level=%s ts=%s source=%s msg="..."` 用自定义 handler 复刻字段名（见第 6.4 节的刻意修复） |
| TUI | `github.com/charmbracelet/bubbletea` + `bubbles`（viewport/textarea）+ `lipgloss` + `glamour`（最终 Markdown 渲染） | Bubble Tea 的单线程 `Update/View` 模型天然适配「socket 事件 → UI 状态」；详见第 8.3 节 |
| JSON Schema 校验 | 不引入通用库，各工具手写 `DecodeParams` | 源端只有 9 个工具且参数模型极小（required/default/范围）；通用库的错误文案与 pydantic 不一致，手写更容易锁住 `schema_error` 语义（见 5.3） |
| 测试 | 仅 stdlib `testing` + `net/http/httptest` 假 Anthropic 服务器 | 268 个 Python 测试以表格驱动形式移植，避免 testify 等框架学习成本 |

## 4. 线协议移植规格（`internal/protocol` + `internal/transport`）

### 4.1 信封（对应 `core/bus/envelope.py:8-56`）

| 报文 | JSON 结构（字段顺序即 Go 结构体字段顺序） | 说明 |
|---|---|---|
| 请求 | `{"jsonrpc":"2.0","id":<id>,"method":"<m>","params":{...}}` | `id` 必填且**只能是 JSON 字符串**（`envelope.py:10` 为 `id: str`，pydantic 拒绝数字/布尔，按 `INVALID_REQUEST`、`id=null` 返回）；`params` 缺省 `{}` |
| 成功 | `{"jsonrpc":"2.0","id":<string>,"result":{...}}` | 字段顺序 `jsonrpc,id,result`；**必须**带 `jsonrpc`——Python 客户端 `socket_client.py:91` 以 `if "jsonrpc" in msg` 判别响应，缺失会被静默丢弃导致挂死（`envelope.py:20-23`） |
| 错误 | `{"jsonrpc":"2.0","id":<string\|null>,"error":{"code":<int>,"message":"...","data":...}}` | `data` **恒出现**，无附加数据时为 `null`（`envelope.py:26-29` 的 `data: Any = None` 无 `exclude_none`，`model_dump_json()` 必输出）；字段顺序 `jsonrpc,id,error` |
| 服务端推送 | `{"kind":"event","event":{...}}` | 非 JSON-RPC；客户端按此判别，见 4.4 |

以上三种响应形状均由 P0 的 `testdata/golden/envelopes.jsonl` 锁定（pydantic `model_dump_json()` 实抓），§4.1 的事实以此为准。错误码表（逐字复刻）：`-32700` PARSE_ERROR、`-32600` INVALID_REQUEST、`-32601` METHOD_NOT_FOUND、`-32603` INTERNAL_ERROR。`-32602` INVALID_PARAMS 在源代码中定义但从未发射——Go 版同样不发射，参数校验失败统一返回 `-32600`（见 4.3）。业务错误码：会话不存在 `-32010`、已关闭 `-32011`、忙碌 `-32012`、压缩无 Provider `-32020`、压缩失败 `-32021`（定义见 `core/session/manager.py:28-30,168,177`）；统一用 `HandlerError{Code, Message, Data}` 表达，对应 `envelope.py:45`。

### 4.2 命令（对应 `core/bus/commands.py`，判别字段为 `type`，但路由只看 `method`，见 4.3）

| method | params 字段 | result 字段 |
|---|---|---|
| `core.ping` | `client`（源端不校验，缺省 `"unknown"`，`core/app.py:72-73`） | `server_version`, `uptime_ms`, `received_at` |
| `agent.run` | `goal` | `run_id`（立即返回，run 在后台任务中跑） |
| `event.subscribe` | `topics[]`（fnmatch 模式）, `scope`（默认 `"global"`，或 `"run:<run_id>"`）, `replay_from_run`（可选） | `subscription_id`（`sub-` + 8 位十六进制）, `replayed_count` |
| `session.create` | `mode`（默认 `"chat"`，枚举 `one_shot`\|`chat`）, `title`（默认 `""`） | `session_id`, `status` |
| `session.send_message` | `session_id`, `content` | `run_id`（**同步等待 run 完成才返回**，是长 RPC） |
| `session.get_history` | `session_id` | `messages[]`（回放截断后的历史，见第 5.8 节） |
| `session.close` | `session_id` | `status` |
| `permission.respond` | `tool_use_id`, `decision`（`allow_once`\|`always_allow`\|`deny_once`\|`always_deny`，源端为裸字符串不校验） | `ok`（恒 `true`，含无 PermissionManager 时） |
| `session.compact` | `session_id`, `focus`（默认 `""`） | `summary_tokens`, `saved_tokens` |

### 4.3 服务端分发语义（对应 `core/transport/socket_server.py`）

逐条复刻 `socket_server.py:142-197` 的错误分层（Go 侧写成一张对照表加逐行测试）：

1. 坏 JSON → `PARSE_ERROR`，`id=null`；
2. 信封校验失败（缺 id / jsonrpc 非 2.0 等）→ `INVALID_REQUEST`，`id=null`，`data` 为错误信息字符串；
3. 路由**只按 `method` 字符串**，`params.type` 完全不参与（类型字段可缺省、可与 method 不一致，一律忽略）；
4. 未知 method → `METHOD_NOT_FOUND`（携带请求 `id`）；
5. handler 抛 `HandlerError` → 其 code/message/data；
6. handler 参数校验失败 → `INVALID_REQUEST`，message 固定 `"Invalid params"`，`data` 为校验细节字符串（Go 自有文案，测试只断言 code 与前缀）；
7. 其他异常 → `INTERNAL_ERROR`（通用文案，不泄漏细节）；
8. 单行超过 64MiB → 回 `INVALID_REQUEST`「Request too large」后**关闭该连接**（`socket_server.py:130-132`）。Go 侧不能用 `bufio.Scanner` 默认上限，须以 `bufio.Reader.ReadBytes('\n')` 读满 64MiB 并做上限检查。

进程级语义：

- 启动先探活：尝试连接 `host:port`，连通即认定已有 core 在跑，打印 `core already running at …` 并以退出码 1 结束；`ConnectionRefused`/OS 错误才开始监听（`socket_server.py:68-83`）。该探活存在 TOCTOU 窗口且会被任意 TCP 服务误判——第一版原样复刻（Python 客户端与 `kama core status` 依赖此语义），改进列入第 12 节。
- 每连接当前 writer 放入 `context.Context` 供 handler 使用（对应 Python 的 `ContextVar` `_writer_var`，`socket_server.py:33,176`），在 `context` 中取不到时返回错误——对应源端 `LookupError`。
- 每行一个 goroutine 处理（对应 `create_task`）；同一连接的响应/推送写操作由每连接互斥锁串行化，保证整行不交错（源端靠单事件循环 + `drain()` 隐含保证，Go 必须显式加锁）。
- `stop()`：关闭全部连接写端、关监听、`wait_closed` 最多等 2 秒吞掉超时；不等待在途 handler（对应源 `stop()`）。Go 侧关闭顺序在 `internal/app` 的关闭流程里统一编排（见第 5.1 节）。

### 4.4 客户端语义（对应 `core/transport/socket_client.py`）

- `SendCommand(ctx, method, params)`：生成 uuid `id`，登记 `map[id]chan<-Response`，等待结果；源端无超时（`Future` 永久挂起），Go 版签名带 `ctx`，调用方传可控超时（CLI ping 10s 与源一致；TUI 长连接传背景 ctx）；
- `RunEventLoop` 由调用方起 goroutine：按行分发——含 `id` 且在 pending 表中 → 完成对应 Future（`result` 为空值时回 `{}`，对齐源 `result or {}`）；`kind=="event"` → 依次回调已注册的事件 handler（原始 dict 对 Go 版即 `protocol.Event` 接口）；
- 连接 EOF/重置 → 取消全部 pending（错误类型 `ConnectionClosedError` 对应物）；
- 超限行：客户端丢弃该行继续读（与服务端「回错误并关连接」**不对称**，须复刻不对称）；
- 64MiB 行上限两侧一致。

### 4.5 事件（对应 `core/bus/events.py:207-233` 判别联合，共 24 类）

Go 实现：每个事件一个结构体，实现 `EventType() string` 方法；编解码用 `type` 字段 + 类型注册表（`map[string]func(json.RawMessage)(Event,error)`），不追求判别联合的静态完备性，靠 golden 测试保证字段集合。

| 事件 type | 关键字段（除 type 外） | 备注 |
|---|---|---|
| `core.started` | `listen_addr`, `version` | 唯一无 `ts` 的事件；无 `run_id`（另有 5 个 `session.*` 事件也无 `run_id`，合计 6 个） |
| `run.started` | `run_id`, `goal`, `ts` | |
| `run.finished` | `run_id`, `status`（`success`\|`failed`）, `reason`（可空）, `steps`, `ts` | reason 含 `exceeded_max_steps`\|`cancelled`\|`llm_error`\|… |
| `step.started` / `step.finished` | `run_id`, `step`, `ts` | |
| `tool.call_started` | `run_id`, `tool_use_id`, `tool_name`, `params`, `ts` | |
| `tool.call_finished` | 上 + `elapsed_ms`, `output`（默认 `""`）, `ts` | |
| `tool.call_failed` | 上 + `error_class`, `error_message`, `elapsed_ms`, `attempt`（默认 1）, `ts` | error_class ∈ {`runtime_error`,`timeout`,`schema_error`,`permission_denied`,`rate_limited`} |
| `llm.token` | `run_id`, `token`, `ts` | 仅流式首次尝试发送（见 5.5） |
| `llm.usage` | `run_id`, `input_tokens`, `output_tokens`, `cache_read_input_tokens`, `cache_creation_input_tokens`, `context_pct`, `ts` | |
| `llm.model_selected` | `run_id`, `model`, `strategy`（`static`\|`rule_based`\|`cost_budget`）, `ts` | |
| `log.line` | `run_id`, `level`, `source`, `message`, `ts` | |
| `session.created` | `session_id`, `mode`, `ts` | 以下 session.* 事件**均无 run_id**，永不匹配 `run:<id>` 作用域订阅 |
| `session.message_received` | `session_id`, `content`, `ts` | |
| `session.waiting_for_input` | `session_id`, `last_run_id`, `ts` | TUI/CLI 靠它判定一轮结束 |
| `session.resumed` / `session.closed` | `session_id`, `ts` | |
| `context.compacted` | `session_id`, `run_id`, `original_tokens`, `summary_tokens`, `ts` | |
| `permission.requested` | `run_id`, `tool_use_id`, `tool_name`, `params`, `param_preview`, `session_id`, `ts` | |
| `permission.granted` | `run_id`, `tool_use_id`, `decision`（`allow_once`\|`always_allow`\|`auto_allow`）, `ts` | auto_allow 不广播（见 5.6） |
| `permission.denied` | 同上，decision ∈ {`deny_once`,`always_deny`,`auto_deny`}（超时拒绝走 `timeout` 决策，见 5.6） | |
| `subagent.started` / `subagent.finished` | `run_id`（子）, `parent_run_id`, `description`, `status`（后者）,`ts` | |
| `skill.invoked` | `skill_name`, `arguments`, `run_id`, `ts` | |

时间戳 helper：`nowISO()` 以 `time.Now().UTC().Format("2006-01-02T15:04:05.000000-07:00")` 产出与 Python 同形的 `+00:00` 微秒格式（Go 的 `RFC3339Nano` 会输出 `Z` 且尾零裁剪不同，语义等价但横向 diff 时噪音大，故统一手写格式）。

### 4.6 广播与回放（对应 `transport/ipc_broadcaster.py` + `core/app.py:158-206`）

- `Subscribe(writer, topics, scope) → "sub-"+uuid4hex[:8]`；同一连接可多次订阅；`Unsubscribe(writer)` 按连接身份移除其全部订阅。
- 匹配：先 `fnmatch` 任意 topic 命中（模式如 `step.*`），再作用域过滤：`global` 全收、`run:<id>` 精确匹配事件 `run_id`、其他字符串永不匹配。对 `session.*` 事件因无 `run_id`，`run:` 订阅永不命中（第 4.5 节注）。
- fnmatch 实现：Go 无现成等价物（`path.Match` 语义接近但不支持 `*` 跨 `/` 的差异与 Windows 大小写折叠）。写一个小函数 `topicMatch(pattern, topic)` 并统一供广播与回放两处调用（源端两处重复实现，Go 收敛为一处，键盘表驱动测试覆盖 `* ? [seq]` 与大小写）。
- **投递模型决议（第 12 节 D5）**：源端在事件发布路径上顺序 `write + drain` 到每个订户，任一慢客户端阻塞发布者与全体订户。Go 版推荐改为每连接一个出站队列（goroutine 串行写自己连接）： well-behaved 客户端的可见行为不变、慢客户端不再拖死系统；代价是队列满时需要策略（阻塞发布 / 断开慢连接 二选一）。P1 先实现「无限缓冲 + 顺序写」保 parity，P9 再按决议收紧上限。
- 回放：`event.subscribe` 带 `replay_from_run` 时，**先**同步回放 `events.jsonl` 历史**再**登记订阅（源实现存在「读完到订阅之间事件丢失」的窗口，`core/app.py:158-206`）——第一版复刻并在代码注释标明。回放文件定位：先 cwd 的 `runs/<run_id>/events.jsonl`，不存在再 glob `~/.kama/sessions/*/runs/<run_id>/events.jsonl` 取第一个；缺失静默回 0；逐行解析跳过坏行；只按 topic 过滤、不按 scope；整批一次写出；不写 trace。
- cwd 家目录双轨：`runs/`、`.kama/config.toml`、`.env`、`.kama/context.md`、`.kama/skills`、`.kama/agents` 均相对当前工作目录；`~/.kama/*` 为用户目录。Go 版全部保持（用 `os.UserHomeDir()` + `filepath.Join`），并为测试注入 `cfg.HomeDir` 以免污染真实目录。

## 5. 核心执行链移植规格

### 5.1 装配顺序（对应 `core/app.py:209-292` `CoreApp.run()`）

Go `internal/app.Run()` 严格按序执行，顺序本身是行为（MCP 在监听前启动、trace 最先订阅总线）：

| # | 步骤 | 失败策略 |
|---|---|---|
| 1 | `config.Load()` + 日志初始化（`setup_logging` 对应物） | 配置错误 → 打印 `Config error: …` 退出 1（复刻 `SystemExit` 文案） |
| 2 | TraceWriter 创建并订阅 EventBus（订阅序号 #1） | 文件路径不可写则按源行为仅在写入处吞错 |
| 3 | PermissionManager（读取 `~/.kama/policy.toml`；源端此时只是为了计数也必须读文件） | 文件不存在 → 空表；坏行跳过（见 5.6） |
| 4 | Broadcaster 订阅 EventBus（#2） | — |
| 5 | SessionStore（`~/.kama/sessions`）+ AnthropicProvider（供压缩复用） | 缺 `ANTHROPIC_API_KEY` → 退出并提示（`llm/provider.py:47-55`） |
| 6 | McpServerManager.StartAll（**在开始监听之前**） | 单服务器失败只记日志跳过，daemon 存活（见 5.9） |
| 7 | SessionManager（注入 Runner 工厂） | — |
| 8 | SocketServer 注册 9 个方法（顺序：ping, agent.run, subscribe, create, send_message, get_history, close, permission.respond, compact） | — |
| 9 | `server.Start()`（含重复实例探活）+ 输出全量配置转储日志 | 探活命中 → 退出 1 |
| 10 | `signal.NotifyContext(SIGINT, SIGTERM)` 阻塞等待 → 关闭流程 | 关闭：取消仅 `agent.run` 的在途任务（`send_message` 内联任务源端未被追踪，Go 版一并纳入 WaitGroup 等待，属良性差异）→ `mcp.StopAll()` → `server.Stop()` → `trace.Stop()` |

handler 逐条对照（`core/app.py`）：

- `_ping_handler`：不校验参数，`client` 缺省 `"unknown"`；返回 `server_version`（Go 版先固定 `"0.0.1"` 与源保持一致，见 12 节 D10）、`uptime_ms`（单调钟差）、`received_at`。
- `_agent_run_handler`：创建 `one_shot` 会话（title 取 `goal[:40]`）、生成 `run_id`（`new_run_id()`）、起后台任务执行 `send_message`、立即返回 `run_id`（run 任务集合随完成自动摘除）。
- `_session_send_handler`：同步等待整轮 run 结束（长 RPC，客户端 Go 侧靠 ctx 控制）。
- `_permission_respond_handler`：无 PermissionManager 时也回 `ok=true`。

### 5.2 执行上下文与 system prompt（对应 `core/context.py` 全文 85 行）

`ExecutionContext{RunID, Goal, MaxSteps, PrefillMessages, SessionNotes, GlobalContext, ProjectContext, Messages, Step, Status, Reason, Result, SystemPromptOverride}`，规则：

- 初始化：`PrefillMessages` 非空则深拷贝为 `Messages`；否则 `Messages=[{role:"user", content: Goal}]`；
- `SystemPrompt(base)`：`[override 或 base]` + 非空时依次拼 `"\n\n## Global Context\n"+strip(global)`、`"\n\n## Project Context\n"+strip(project)`、`"\n\n## Session Notes\n"+strip(notes)+"\n\nRemember important durable facts by calling note_save."`（三段上下文分别来自 `~/.kama/context.md`、`.kama/context.md`、`memory/loader.py` 读取的会话 `notes.md`，读不到为空串；Go 版用 `strings.TrimSpace` 对齐 Python `strip`）；
- `AddToolResult`：连续的工具结果合并进同一条 `role=user` 消息（`content` 为 `tool_result` 块数组），`is_error` 仅错误时出现；
- 状态机：`running → success | failed(reason)`，终态不可逆；reason 取值 `cancelled | llm_error | exceeded_max_steps`。

### 5.3 工具系统（对应 `core/tools/`）

注册表对应物（`registry.py:6-27`）：`map[string]Tool` + 插入序切片（Go map 无序，必须显式维护 order 切片，否则 `tool_schemas()` 顺序与源不一致 → 缓存命中率与快照都受影响）；同名覆盖后者。

内置工具清单（参数模型为 pydantic `extra="ignore"`，任务工具为裸 dict；Go 侧每工具手写 `DecodeParams`，规则：未知字段忽略、必填缺失/类型错误/越界 → `schema_error`，错误文案自有但须稳定）：

| 工具 | 参数（默认值/范围） | 行为要点（全部复刻） |
|---|---|---|
| `bash` | `command` 必填；`timeout` 默认 60，1..120 | `create_subprocess_shell` 等价 shell（Unix `/bin/sh -c`，Windows `cmd /c` 的 `ComSpec`）**不设 cwd**（继承 daemon 进程 cwd）；stderr 并入 stdout；超时 kill 并回 `[timeout after Ns]`（归类 `timeout`）；输出 >64KB 截断为前 64KB + `\n[truncated]`（按字节）；非零退出回 `[exit N]\n<输出>` 且归类 `runtime_error`；空输出回 `[no output]` |
| `read_file` | `path` 必填 | 守卫：路径分量含精确 `..` 才拒绝（`PermissionError` 上浮为 `runtime_error`）；**绝对路径放行**（怪癖，见 D2）；>512KB 截为前 512KB + `\n[truncated]`；不存在错误上浮 |
| `write_file` | `path`, `content` 必填 | 同 `..` 守卫；内容 UTF-8 >1MB → `runtime_error`「content too large」；自动建父目录；回 `wrote N bytes to <path>` |
| `list_dir` | `path` 默认 `"."`；`max_depth` 默认 2，1..4 | `..` 守卫；树形 `├──/└──`、目录优先排序、含隐藏文件；深度 4 / 条目 200 双上限，溢出回 `... (truncated)` |
| `note_save` | `content` 必填 | strip 后为空 → `runtime_error`「empty content」；追加写会话 `notes.md`；回 `"saved"` |
| `task_create` | `subject`, `description?`, `blocked_by?[]` | 裸 dict 解析，`int(str(x))` 强转；产出单行 JSON |
| `task_get` | `task_id` | 不存在 → `runtime_error` |
| `task_list` | 无 | `[ ]/[>]/[x] #id: subject (blocked by: […])` 格式（见 5.10） |
| `task_update` | `task_id`, `status?`, `add_blocked_by?`, `remove_blocked_by?` | status 仅 `pending\|in_progress\|completed`，非法值 `runtime_error` |

路径 `..` 判定细节：Python `Path.parts` 成员判定意味着 `..foo` 放行、`a/../b` 拦截。Go 实现用 `strings.FieldsFunc` 按 `/` 与 `\` 双分隔符拆分后逐段比对 `".."`（Windows 下 Python 的分量语义与 Go 不同，此处以「双分隔符拆分」统一行为，并写跨平台表测）。

### 5.4 工具调用管线（对应 `core/tools/invocation.py:64-209`，永不抛错）

固定流水线（每步发对应事件，顺序不可调换）：

1. 无条件发 `tool.call_started`（含原始 params）；
2. 工具不存在 → `tool.call_failed{runtime_error, "unknown tool: <name>"}` 并返回错误型 `ToolResult`；
3. `DecodeParams` 校验失败 → `schema_error`（不重试）；
4. 权限：`PermissionManager.CheckAndWait`（见 5.6）→ 允许且 decision 非 `auto_allow` 才发 `permission.granted`；拒绝发 `permission.denied`（非 `auto_deny`）并返回固定文案结果「Permission denied by user. You may not execute this command. Try an alternative approach or ask the user what to do.」（错误类 `permission_denied`）；
5. 执行循环：最多 3 次尝试（`_MAX_RETRIES=2`），单次超时 120s（`context.WithTimeout`）；成功发 `tool.call_finished{elapsed_ms, output}`；
6. 失败分类：`RateLimitedError → rate_limited`；超时 → **立即终止不重试**，回 `timeout`；工具 `Result.IsError` → 取其 `ErrorType` 或 `runtime_error`；
7. 仅 `{runtime_error, rate_limited}` 可重试：发 `tool.call_failed{attempt=N}` 后退避 `2s × 2^(N-1)`（2s、4s），Go 侧退避须可被 ctx 中断，测试注入 0 退避；
8. 全部失败后发终态 `tool.call_failed` 并返回错误 `ToolResult`（`content` = 错误消息）。

已知副作用须复刻并在文档/测试点名：bash 非零退出归 `runtime_error`，故一条失败的 bash 命令最多被**真实执行 3 次**。

### 5.5 LLM 层（对应 `core/llm/`）

类型（`types.py:6-29`）：`UsageStats{InputTokens, OutputTokens, CacheRead, CacheCreation, ContextPct}`、`ToolCallBlock{ID, Name, Input json.RawMessage}`、`Response{StopReason, ToolCalls, Text, Usage, ThinkingBlocks []json.RawMessage}`。**红线**：thinking 块（含 `signature`）与工具 `input` 必须以 `json.RawMessage` 原样保存、禁止经 `float64`/`map[string]any` 往返（extended thinking 对签名逐字回传有要求，数值精度亦不可漂移）。

Anthropic 实现（`provider.py`，手写 HTTP 时按此逐项对照）：

- 构造：`ANTHROPIC_API_KEY` 缺失 → 启动检查报错退出（注入点便于测试：可注入 `*http.Client` 与 baseURL）；
- 请求：`POST /v1/messages`，`stream=true`，`max_tokens=8192` 硬编码（`:88`）；
- 系统提示双断点缓存：system 为单块 `cache_control:{type:"ephemeral"}`（`:72-78`）；tools 数组**仅最后一个工具**追加同款 `cache_control`（拷贝后写，`:80-84`）；
- 流式：逐 `text_delta` 发 `llm.token`——**仅第 1 次尝试发送**，且在发任何 token 前先发 `llm.model_selected{strategy:"static"}`；流结束后发 `llm.usage`；`Response.Text` 取流式拼接文本而非 final message 的文本块（`:156`）；
- 最终消息处理：`tool_use` 块转 `ToolCallBlock`，`thinking` 块原样保留并置于助手消息最前，`stop_reason` 缺省回填 `"end_turn"`；
- `context_pct = input_tokens / window`，窗口表 `claude-sonnet-4-6 / claude-haiku-4-5-20251001 / claude-opus-4-7` 均为 200_000，未知模型回退 200_000（`:16-30,128`）；注意只算 input（含缓存读吗——源端用 `input_tokens` 字段原值，复刻，不自行改口径）；
- 重试：共 3 次尝试，退避常量 `(1.0, 2.0, 4.0)`（`_MAX_STREAM_RETRIES=3`，`:22-23`），实际等待取 `_RETRY_BACKOFF_S[attempt-1]` 即第 1、2 次失败后各等 1s、2s（`:98-115`）；**只重试三类传输错误**——`httpx.RemoteProtocolError`（远程协议断开）、`httpx.ReadError`、`httpx.ConnectError`（连接失败），Go 对应面为连接重置/读失败/连不上的 `net.Error` 与 `io.ErrUnexpectedEOF` 类错误，P0 spike 须以源端实际捕获面定案分类表；HTTP 状态错误（4xx/429/5xx）与 SDK 层校验错误不进重试，直接上抛，由主循环归为 `llm_error` 终止 run；
- 重试与既发事件的关系（源码实证，须复刻）：每次尝试都把 `text_parts` 清空重攒，但 `llm.token` 仅 `attempt==1` 发送——故第 1 次尝试流中途断开时，客户端已收到的残缺文本**不会回滚**（TUI 侧靠终局 finalize 收口）；Go 实现须在测试里固化这一形态，注释写明来源行号。
- SSE 解析要点：按行读 `data:`，处理 `message_start`（取 usage）、`content_block_start/delta`（分发 `text_delta`/`thinking_delta`/`input_json_delta`）、`message_delta`（stop_reason+usage）、`message_stop`、`ping`、以及 `event: error`；每个工具调用的 `input_json_delta` 片段须拼接完整后才反序列化。

TracingProvider 装饰器（实际路径 `core/trace/provider.py:19-98`，旧文档误写为 `core/llm/tracing_provider.py`）：调用前后各发一条 trace 记录（`api_call` 含 `{messages, tool_schemas, system}` 或仅计数摘要；`api_response` 含 `{stop_reason, text, tool_calls, usage, latency_ms}` 或精简版），异常不写 trace 且原样上抛；`include_llm_payload=false` 时只留摘要。

### 5.6 权限系统（对应 `core/permissions/`）

静态策略（`policy.py:40-49`）：`bash=ASK, write_file=ASK, read_file/list_dir/note_save=ALLOW`，未登记工具（含 `task_*`、`spawn_agent`、MCP 工具）兜底 ASK。`ToolPolicy{Default, AllowPatterns[], DenyPatterns[]}`。

bash 的 outside-cwd 启发式（`policy.py:16-23`，逐字搬运常量，Go `regexp` RE2 兼容此六条）：

```
(^|\s)/[^\s]        绝对路径
(^|\s)~             波浪号家目录
(^|\s)\.\.(/|$|\s)  父级穿越
\$\{?HOME\b         $HOME
\$\{?PWD\b          $PWD
(^|\s|;|&&|\|\|)cd(\s|$)   显式 cd
```

静态评估四层（`policy.py:75-105`）：① `deny_patterns`（仅 bash）→ DENY；② outside-cwd 命中 → 强制 ASK（不可被 allow 绕过）；③ `allow_patterns` → ALLOW；④ 工具默认。

运行时六层（`manager.py:65-146`，Go 用 `sync.Mutex + map[toolUseID]chan<-Decision` 复刻 Future 挂起）：

1. 静态 DENY → 立即 `(false, auto_deny)`，不可缓存；
2. outside-cwd 标志随后续判断；
3. 非 outside 时依次查：会话级缓存 `(sessionID, tool)` → 持久化缓存 `tool` → allow_patterns → 默认 ALLOW/DENY（命中即以对应 `auto_allow/auto_deny` 返回）；
4. ASK 或 outside → 登记 pending、经回调发 `permission.requested`（含 `param_preview`：bash→`command`、read/write/list→`path`、note_save→`content`，截断 60 字符 + `…`，格式 `key='value'`，其余工具用 `str(params)[:60]`，`policy.py:52-71`）；
5. 等待 `permission.timeout_s`（默认 60，0=不限时）→ 超时 `(false, "timeout")`，并清理 pending；
6. `Respond(toolUseID, decision)` 解挂并应用：`allow_once` 放行不缓存；`always_allow/always_deny` 写会话缓存 + 持久化表并落盘；`deny_once` 及未知决策一律拒绝不缓存（`manager.py:158-190`）；不明 id 的 respond 静默忽略；
7. `CancelSession(sessionID)`：把该会话全部 pending 以 `deny_once` 拒绝（会话关闭/取消时调用）。

持久化（`storage.py:5-44`）：`~/.kama/policy.toml` 手写极简格式——表头注释 + `[always]` 段 + 按工具名排序的 `tool = "allow"|"deny"` 行；解析只认 `allow|deny` 两值（其他值如 `auto_*` 跳过）。Go 侧读用同一极简解析器（不引入 TOML 全解析），写用 `os.WriteFile` 整文件重写并保持排序与注释行。注：`permissions/errors.py` 的 `PermissionDeniedError` 源端未被使用，不移植。

### 5.7 Agent 主循环与 Runner（对应 `core/loop.py`、`core/runner.py`）

主循环（`loop.py:69-175`）每步：`StepStarted` → `provider.Chat(messages, registry.ToolSchemas(), system=ctx.SystemPrompt(默认语))` → 拼助手消息（thinking 块置首、非空 text、`tool_use` 块）→ 若本步有 tool_use 则**顺序**逐个 `InvokeTool` 并 `AddToolResult`（同一步多结果合并一条消息）→ 终止判定 → 自动压缩判定 → `StepFinished`。

终止规则（顺序敏感）：

- `stop_reason == "end_turn"` → `success`，`result` = 回复文本（优先于同一步的 max_steps 判定）；
- `step >= max_steps`（默认 20，配置 `agent.max_steps`）→ `failed/exceeded_max_steps`；
- LLM 调用抛 `CancelledError`（Go：ctx 已取消）→ 标记 `failed/cancelled` 后**原样上抛**；
- 其他 LLM 异常 → 记日志后 `failed/llm_error` 结束（主循环层不重试）；
- 工具错误**永不**终止 run；
- 特例：`stop_reason == "max_tokens"` 且带 tool_calls → 为每个调用追加合成错误结果，固定文本「Error: output token limit reached before this tool call could be completed. Please break the task into smaller steps and try again.」并**继续循环**（`loop.py:135-146`，逐字搬运）；
- 自动压缩：run 未结束 && 本步有 tool_use && compactor 非空 && 阈值 >0 && `usage.context_pct >= 阈值` → 调用压缩器改写上下文（循环默认阈值 0.80，实际由配置 `compaction.auto_threshold` 注入，默认 0 表示禁用）。

Runner（`runner.py:143-262` `RunAndCapture` → `RunOutcome{Status, Result, Reason}`）：

1. `run_id` 未给则 `new_run_id()`（格式 `YYYYMMDD-HHMMSS-` + uuid 前 6 位，UTC，`core/runs.py`）；
2. 路径与历史：会话型 run → `runs_dir/<sid>/<run_id>/`、历史为 `store.ReadMessages(sid)`、备注为 `store.ReadNotes(sid)`；无会话 → cwd `runs/<run_id>/`、历史 `[user goal]`；`mkdir -p`；
3. 装配上下文三层文本（`~/.kama/context.md` / `.kama/context.md` / notes.md）与 `TaskManager(<run>/.tasks)`；
4. 订阅 `EventWriter(<run>/events.jsonl)` 并发 `run.started`；Provider 注入或新建 `AnthropicProvider`，trace 开启则包 `TracingProvider`；
5. 工具注册顺序（决定 schema 插入序，逐字复刻）：`read_file, bash, write_file, list_dir, task_create, task_update, task_list, task_get` → `note_save`（仅会话型）→ `spawn_agent, agent_result`（仅有 provider+bus+run_id 时，深 0）→ MCP 工具；白名单（技能/subagent 限定）过滤；
6. `Compactor` 注入（会话型目录为 session_dir，无会话为 run_path）、`AgentLoop` 注入阈值，执行循环；
7. 收尾：发 `run.finished{steps}`；会话型把本轮新增后缀 `messages[prefillLen:]` 追加进 `thread.jsonl`（带 run_id）；
8. ctx 取消 → 标记 `cancelled`、发 finished 后上抛（源 `runner.py:255-256` 语义，Go 用具名错误返回）。

### 5.8 会话与上下文压缩（对应 `core/session/`、`core/compact/`）

存储布局（`core/<sid>/` 为 `~/.kama/sessions/<sid>/`）：

```
meta.json        indent-2 JSON + 尾随换行；字段见 model.py:21-30：id, mode, status, title, created_at, updated_at, run_ids[]
thread.jsonl     每行 {ts, role, content, run_id?}，append 写；重写前备份为 thread_<ts>.jsonl.bak
notes.md         note_save 追加目标
summary_<YYYYMMDD_HHMMSS>.md   每次成功的压缩产出
runs/<run_id>/   events.jsonl、.tasks/
```

- `ReadMessages`（`store.py:81-108`）：逐行解析，跳空行/坏 JSON（记行号告警）、只收 `user|assistant`、剥除 `ts`/`run_id`、尾部孤儿 `tool_use` 截断（`_trim_orphan_tool_use:111-130`，从第一个失衡 tool_use 起截尾）、`truncate_tool_results`（8000/4000 字符，见下）；
- 存储层读写须保持 append-only 与「重写前备份 .bak」语义；并发靠 Manager 的每会话锁（Go：`map[sid]*sync.Mutex` + `TryLock` 模拟源端 `lock.locked()` 忙碌判定，失败映射 `-32012`）。

截断预算（`compact/budget.py:5-37`）：`LIMIT=8000, KEEP=4000`，纯函数，标记文案 `"\n[... {omitted} chars omitted. Full output in run events.]"`。**怪癖**：唯一调用点在 `ReadMessages` 回放且传的是模块常量，配置里的 `tool_result_limit/tool_result_keep` 只解析不生效（活历史不截断）。第一版复刻常量行为，修复与否见 D3。

Compactor（`compactor.py:65-188`）：序列化规则——`[ROLE]` 头、text 原样、`<tool_call name= id=>`、`<tool_result id=>`、thinking 块丢弃；token 估算 `sum(len(str(content)))//4`；单次调用 Provider（run_id 固定 `"compact"`、静默总线、tools 空、system 固定句、user 内容 = 固定六段提示词 +（可选 focus 行：以 `IMPORTANT` 追加，`:119-120`）+ `"\n---\n"` + 历史文本）；六段模板原文搬运（`compactor.py:18-45`：Original Goal / Completed Steps / Key Constraints & Discoveries / Current File State / Remaining TODOs / Critical Data）；失败或空摘要 → 返回 None 不改历史；成功 → 历史替换为 `[{user, summary}, {assistant, "Understood, I'll continue from this summary."}]`、写 summary 文件（目录递归创建）、发 `context.compacted`；`summary_tokens` 取 usage.output 或 `len//4` 兜底。

SessionManager（`manager.py`）要点：

- 内存态：`map[sid]*Session`，启动**不重hydrate**——重启后旧 sid 一律 `-32010`（怪癖 D4）；
- `Create`：`sess-` + uuid4 hex 前 12，落盘 `meta.json`，发 `session.created`；
- `SendMessage`（`manager.py:75-147`，严格按源顺序）：`_get_session` 不存在 → `-32010`；`lock.locked()` → `-32012`；关闭 → `-32011`；若当前 `waiting_for_input` 先发 `session.resumed`；**直接** `append_message(sid, "user", content)`（此步不带 run_id，`/cmd` 原文留档）→ 发 `session.message_received` → title 为空时取 content 前 40 字 → `run_id` 生成（agent.run 路径由 handler 预生成传入）、追加进 `session.run_ids`、刷新 `updated_at` 并 `write_meta`；**技能解析在服务端、且在 append 之后**：content 以 `/` 开头取首词为技能名、其余为参数 → 命中则 `goal=render(body, $ARGUMENTS)`、`system_override=body`、`whitelist=allowed_tools or None`、发 `skill.invoked`；未命中原样作 goal，不报错；调用 runner 执行整轮；收尾刷新 `updated_at`，`one_shot` 关闭发 `session.closed`，`chat` 置 `waiting_for_input` 发 `session.waiting_for_input{last_run_id}`，最后 `write_meta` 落盘并返回 run_id；
- `Compact`：无 Provider → `-32020`；压缩返回 None → `-32021`；成功走 `write_compacted`（备份 + 整表重写为合成二元组）并回 token 统计；
- `Close`：忙碌拒绝（`-32012`）；关闭时应调用权限的 `CancelSession` 拒绝在途审批。

### 5.9 MCP（对应 `core/mcp/`）

- 配置：`[[mcp.servers]]` 表项 `McpServerConfig{name 必填, transport: stdio|tcp, command, args[], env{}, host="localhost", port=3000}`（`config.py:59-72`）；
- 传输：stdio 子进程（`exec.Command`，环境 = 进程环境∪配置 env 合并，stderr 后台 goroutine 排空防管道死锁，行上限 64MiB）；tcp 直连 `host:port`；
- 握手：`initialize{protocolVersion:"2024-11-05", capabilities:{}, clientInfo:{name:"kama-claude", version:"0.1"}}` 后发通知 `notifications/initialized{}`（`client.py:74-79`，版本号硬编码 "0.1"，不要用主版本）；
- 调用：`tools/list{}` 取 `name/description/inputSchema`；`tools/call{name, arguments}` 结果只拼接 `content[type=="text"]` 以 `"\n"` 连接，非文本丢弃；
- 帧同步：单调递增 id + 串行锁；跳过坏 JSON 与通知（id 缺失）；匹配用 `strconv.Itoa(id)` 字符串化（Python `str(id)` 语义）；每方法调用 30 秒超时（读下一条匹配响应计）；EOF/EOF 类 → `Unavailable` 错误；行超限 → `Unavailable`；响应含 `error` → `McpToolError("<message> (code=<N>)")`；
- 关闭：stdio 先 `terminate`（Go：发 SIGTERM；Windows 无信号概念则 `TerminateProcess` 近似）等 5s，再 kill；
- Manager：顺序 `start_all`，任一服务器连接/列表失败只记日志跳过（daemon 照常起）；stdio 缺 command 校验拒绝该项；
- 工具包装（`mcp/tool.py`）：注册名 `"{server}__{tool}"`（双下划线，服务器名含双下划线会撞名——原样复刻，不做转义）；schema/description 缺失回退空串/默认描述；`DecodeParams` 无（`params_model=None`，参数原样透传）；`Invoke` 永不抛错：不可用/工具错/未知异常一律回 is_error + `runtime_error`。

### 5.10 任务 / 技能 / 子 Agent（对应 `core/task/`、`core/skills/`、`core/subagent/`、`core/agents/`）

任务（`core/task/`）：每 run 一个目录 `<run>/.tasks/`，文件 `task_<id>.json`（indent-2）；`Task{id, subject, description, status, blocked_by[], created_at, updated_at}`，status 仅 `pending|in_progress|completed`（无 blocked 态）；管理器构造时扫描已有 id 取 `max+1` 为_next_id，**单循环无锁**（Go 版需加 mutex，源端靠 asyncio 单线程，行为等价）；create 校验 blocked_by 均存在；update 校验 status 合法；置 completed 时自动从所有其他任务的 blocked_by 中摘除自己并刷新其 `updated_at`（`manager.py:105-115`）；blocked_by 不门控任何状态转移、无环检测（复刻）；list 容忍坏文件跳过、`format_list` 输出 `[ ]/[>]/[x] #id: subject (blocked by: [2, 3])`。任务实例按 run 隔离、跨 run 不续存（与 Runner 装配一致）。

技能（`core/skills/loader.py`）：手写 frontmatter 解析（正则 `^---\n(.*?)\n---\n` DOTALL）——键 `name`（剥单引号）、`description` 支持 YAML 块标量 `>`（折叠为空格）与 `|`（换行保留）、`allowed_tools:` 头后的 `- item` 行追加（怪癖：正文里任意以 `- ` 开头的行都会误入 allowed_tools，复刻）；无 frontmatter 时 name=文件名 stem、body=全文；正文即模板，`$ARGUMENTS` 替换为参数串。搜索序：`.kama/skills` > `~/.kama/skills` > builtin 目录，每目录试 `<name>.md` 与 `<name>/SKILL.md`，解析失败即返回 None 不再向下找；`list_all` 按 builtin→global→local 覆盖，TUI 斜杠菜单用它。builtin 四技能原样以 `embed.FS` 嵌入：`init`（无 `$ARGUMENTS`）、`orchestrate`、`review`、`summarize`（白名单见源 `*_SKILLS` 定义与各 md 头）。

配置文件型 Agent（`core/agents/loader.py`）：`AgentProfile{name, description, system_prompt, allowed_tools=[], model=""}` 读 TOML `[agent]` 段（`description/system_prompt/allowed_tools/model`）；查找序 `.kama/agents/<name>.toml` > `~/.kama/agents/` > builtin；文件存在但解析失败→返回 None 不回退下一级。builtin 三份（`planner/executor/reviewer`，model 均 `claude-sonnet-4-6`，白名单各异，reviewer 名为只读但白名单含 bash 靠提示词约束）原样嵌入。怪癖：profile 的 `model`/`description` 在子 Agent 执行时**不被使用**（子用父 provider/model），仅存在于加载器类型中，复刻之。

子 Agent（`core/subagent/tool.py`，328 行）：

- 参数模型（pydantic extra=ignore）：`description`（3–5 词展示名）、`prompt`（自包含、无父历史）、`run_in_background` 默认 false、`subagent_type` 默认 `""`；
- 递归深度：根 depth=0，`depth>=2` 时 `spawn_agent` 的 `Invoke` 直接拒绝，固定回 `Subagent nesting limit (2) reached; cannot spawn further subagents.`（`is_error / runtime_error`，`:111-116`）；且仅当当前 depth<1 时才把子 `spawn_agent`（depth+1）与 `agent_result` 注册进子注册表（`:257-272`，并受 allowed 白名单过滤）——实际可达层：根派子、子派孙，孙的注册表里根本没有 `spawn_agent` 工具（若模型仍幻觉调用，则走「unknown tool」路径）；
- 装配：profile（若 `subagent_type` 非空，查不到则静默按全工具无覆盖执行）→ 子 `run_id` 新生成 → `ExecutionContext{goal=prompt, max_steps=与父相同, system_override=profile.system_prompt}` → 新建子 EventBus 并**逐事件原样桥接到父总线** → 同一 `PermissionManager` 与同一 `session_id`（权限审批穿透子层是源行为）；在父总线发 `subagent.started`；
- 执行：后台走 goroutine + `BackgroundTaskRegistry`（`subagent/registry.py`：`map[runID]{task, ctx}`，无清理逻辑，Go 版加完成即删除须配套 `agent_result` 查不到的语义测试）；前台 `mkdir <runs>/<child>` 后等循环终局；终局发 `subagent.finished{status}`（父总线）；
- 返回：前台成功回 `child_context.result`，为空时回固定兜底「Subagent completed with no text output.」；失败回 `result` 或固定句 `Subagent failed (status=<status>, reason=<reason>)`，且 `is_error=true, error_type="runtime_error"`；后台立即回文本「Subagent started in background. run_id=<id>. Use agent_result(run_id='<id>') to retrieve result.」（`tool.py:163-169`，逐字搬运）；
- 子注册表（`:221-274`）：基础四工具 + 挂在**子** `.tasks` 上的 Task 四工具，按 profile.allowed 非空过滤；MCP 工具不进子注册表（复刻）；
- `agent_result{run_id}`：未知 → `is_error` 文本「Unknown run_id: <id>. Only background subagents can be queried.」；未完成 → 纯轮询回 `still running`（不等待）；已取消 → 「Subagent was cancelled.」；任务异常 → 「Subagent raised an exception: <exc>」；完成 → `context.result` 或兜底「Subagent completed with no text result.」（注意与前台兜底 `no text output` 的一字之差，逐字复刻）。

### 5.11 事件总线 / 落盘 / 追踪（对应 `core/events/`、`core/trace/`、`core/runs.py`）

- EventBus：订阅者列表按注册序同步顺序发布；源端**无退订、无错误隔离**（一订阅者抛错中断后续者）。Go 版改进：`Subscribe` 返回可调用的退订函数、每个订阅者调用 recover 后记日志继续（遍历顺序不变；对 well-behaved 订阅者行为等价），此为在案良性差异（D6）。
- EventWriter：目录递归创建、append 打开、`Write` 后立即 `Sync/flush` 每条（写后刷盘，`writer.py:14-43`），OS 错误吞掉只记日志。Go：每事件一次 `WriteString + Sync`（可加小批合并，但第一版逐条保真，性能不够再优化并跑 e2e 基准）。
- `new_run_id()`：`"20060102-150405-" + uuid[:6]`（`uuid.New().String()[:6]` 取前 6 位十六进制，去连字符近似对应 Python `uuid4().hex[:6]`）。
- Trace 记录（`trace/record.py:8-22`）：`{ts, direction, layer, kind, run_id?, step?, client_id?, data}`；direction 取值 `CLIENT→CORE | CORE→CLIENT | CORE | CORE→LLM | LLM→CORE`；layer ∈ {`ipc,event,llm`}；kind ∈ {`command,response,error,push,event,api_call,api_response`}。Writer：无界队列 + 单 drain goroutine、每条 append+flush、Stop 时排空后取消（对应 `writer.py:9-44`；Go 用带缓冲 channel + `done` 通道实现「入队不阻塞、停机排空」）。文件默认 `~/.kama/traces/daemon.jsonl`，`trace.enabled=false` 时整链路旁路（app 装配处与 TracingProvider 两层开关）。

## 6. 配置移植规格（对应 `core/config.py` 全文 404 行）

### 6.1 默认值与字段（`config.py:11-85`）

| 配置 | 默认 | TOML 键 | 环境变量 |
|---|---|---|---|
| host | `127.0.0.1` | `core.host`（`_apply_toml` 的 core 段） | `KAMA_HOST` |
| port | `7437` | `core.port` | `KAMA_PORT`（非整 → 退出） |
| logging.level | `INFO` | `logging.level` | `KAMA_LOG_LEVEL` |
| logging.file | `~/.kama/logs/core.log` | `logging.file` | `KAMA_LOG_FILE`（空串=禁文件日志） |
| logging.format | `text` | `logging.format` | `KAMA_LOG_FORMAT` |
| agent.max_steps | `20`（>0） | `agent.max_steps` | `KAMA_MAX_STEPS`（>0） |
| llm.default_model | `claude-sonnet-4-6` | `llm.default_model` | `KAMA_LLM_DEFAULT_MODEL` |
| llm.router | `static` | `llm.router`（`static`\|`rule_based`\|`cost_budget`，枚举校验） | 无 |
| trace.enabled | `true` | `trace.enabled` | `KAMA_TRACE_ENABLED` |
| trace.file | `~/.kama/traces/daemon.jsonl` | `trace.file` | `KAMA_TRACE_FILE` |
| trace.include_llm_payload | `true` | `trace.include_llm_payload` | `KAMA_TRACE_INCLUDE_LLM_PAYLOAD` |
| permission.timeout_s | `60.0`（≥0，0=不限时） | `permission.timeout_s` | `KAMA_PERMISSION_TIMEOUT_S`（≥0） |
| compaction.auto_threshold | `0.0`（0..1，0=禁用自动） | `compaction.auto_threshold` | `KAMA_COMPACT_THRESHOLD` |
| compaction.tool_result_limit | `8000`（>0） | `compaction.tool_result_limit` | `KAMA_COMPACT_TOOL_LIMIT` |
| compaction.tool_result_keep | `4000`（>0） | `compaction.tool_result_keep` | `KAMA_COMPACT_TOOL_KEEP` |
| mcp.servers[] | `[]` | `mcp.servers` 数组表 | 无 |

布尔解析：小写后不在 `{0,false,no}` 即 true（仅 `trace.enabled`、`trace.include_llm_payload` 走此规则）。

### 6.2 加载顺序与严格性（`get_config:89-115`，顺序即契约）

1. 先 `load_dotenv(".env", override=False)`（仅 cwd 的 `.env`，真实环境变量优先；`.env` 中的 `KAMA_CONFIG` 也能生效；缺文件静默）；
2. 若环境含 `KAMA_CONFIG` → **只读该文件**（`expanduser` 展开 `~`；文件不存在静默跳过）；
3. 否则依次叠加 `~/.kama/config.toml` → `.kama/config.toml`（后者覆盖前者；各文件不存在则跳过）；
4. 最后 `_apply_env` 覆盖一切（优先级最高）；
5. TOML 语法错误 → `SystemExit("<msg>")` 形态退出（Go：`fmt.Fprintf(os.Stderr, "Config parse error (%s): %v\n", …)` + `os.Exit(1)`，文案对齐）；
6. 未知顶级键或小节内未知键 → 退出（允许集合 `{core,logging,agent,llm,trace,permission,compaction,mcp}`）；类型/范围错误逐项按源文案（例：「Config error: agent.max_steps must be a positive integer」——P0 把 `config.py:118-380` 全部字面量抄成常量表）；
7. 例外：`mcp.servers[]` 条目内未知键静默忽略；多文件时 `servers` 列表是 **append 不是替换**（`config.py:291`，注意与单值键覆盖语义不同，逐键测试守住）；
8. Python 的 `bool` 是 `int` 子类怪癖（`port=true` 能通过 int 校验）**不复刻**：Go 解码到 `interface{}` 后对数值键强制要求浮点整数值（拒绝 bool），并在测试中把该怪癖登记为已知差异。

实现手法：pelletier 解码成 `map[string]any`，按 `_apply_toml` 的段落顺序手写 `applyCore/applyLogging/…`，每段先查未知键集合再逐键做类型断言 + 范围校验，错误信息用源文案。`KAMA_HOST=""` 源端因只判 None 会写入空串——Go 版同样只判「变量存在」以 `os.LookupEnv` 区分未设置与空值，并登记此怪癖的测试。

### 6.3 路径展开

所有 `~` 路径用 `expanduser` 语义：Go 实现 `expandHome(p)`：恰等于 `~` 或以 `~/` 开头才替换为家目录，其余原样（不要用会误伤 `~user` 的第三方逻辑）。

### 6.4 日志（对应 `core/logging_setup.py:15-38`）

- 非法 level 静默回退 INFO；
- stderr 恒开；文件路径非空才开文件 handler（Rotating 10MiB×5，UTF-8，父目录递归创建）；
- text 模板：`level=%(levelname)s ts=%(asctime)s source=%(name)s msg="%(message)s"`，`datefmt=%Y-%m-%dT%H:%M:%S`（本地时区、无时区后缀）；
- json 格式（仅 `format=="json"` 时）：源端是**手拼字符串模板、未转义**，消息含引号即坏 JSON。Go 版**刻意修复**为合法 JSON（键名不变：level/ts/source/msg），这是全案少数先行修复项之一（日志非线协议，修复不影响互通；测试断言合法性而非源端坏形态），登记为 D9。

## 7. 测试移植计划

基线复测（P0 第一件事，已于 2026-12-11 完成）：`grep -r 'def test_' tests --include='*.py' | wc -l` 得 268（unit 257 + integration 11）；目录内 `.py` 文件 unit 38、integration 6 含 `__init__.py`，真实测试模块为 37 + 5。移植原则：每个 Python 测试函数 → Go 表格测试行（可合并同文件多用例为一个 `t.Run` 组），函数计数口径改为「场景数 ≥ 268」。分层：

| 层 | 内容 | 手段 |
|---|---|---|
| L1 单元 | protocol 金测、config 语料表、topicMatch、policy 正则表（六启发式 + 四层/六层）、param_preview、invocation 假工具管线、loop 假 Provider、runner 装配顺序断言、store 临时目录、compactor 假 Provider、budget 纯函数、task 管理器、trace writer、skills/agents 加载器（临时目录 + embed builtin）、mcp 帧同步（内存管道假服务器） | 标准库 `testing`，全表驱动 |
| L2 进程内集成 | SocketServer 真监听 `127.0.0.1:0` 后真客户端往返：ping / 会话全周期 / 权限流（allow_once 执行、deny_once 拦截、always_allow 跨调用缓存）/ subscribe 回放 / 超限关连接 / 重复探活 | 对应源 integration 的 `running_daemon` 场景，但默认走进程内或子进程二选一；子进程版保留（见下） |
| L3 子进程真 daemon | 编译 `kama-core` 二进制，临时端口环境变量启动，轮询 50ms≤3s（对应 `tests/conftest.py` 的 `free_port`+`running_daemon` 力学，但 Go 侧直接监听 `:0` 取端口更稳，保留「占端口失败即退出」断言） | `os/exec` + 临时 HOME |
| L4 假 Anthropic e2e | `httptest` 服务器回放 SSE 脚本（文本增量、thinking、tool_use、usage、max_tokens、传输中断重试、HTTP 429 不重试），驱动真实 `agent.run` 与 `session.send_message` 到成功/失败终局 | 替代源 integration 中需真实 API key 的用例；真实 API 只留一条环境变量门控的 live smoke（`KAMA_LIVE_ANTHROPIC=1`） |
| L5 前端单元 | CLI 打印机纯函数（对应 `test_stdout_printer` 直调模式）；TUI 状态机：构造 model、喂事件 map、断言渲染出的行类型/内容（对应 `test_tui_app.py` 12 测试的「monkeypatch `_append` 收集组件」手法：Go 版把「追加组件」抽象为 model 的 `appendBlock` 并在测试替换收集器）；`_param_summary`/`_preview` 纯函数表 | 无快照测试（与源一致） |

Python 测试文件 → Go 测试文件映射（按主题，文件名以 P0 复测清单为准锚定）：

- 协议层（envelope 7 + commands/events 5）：`internal/protocol/*_test.go` 金测（用 Python 侧实际 `model_dump_json` 抓一份样本存 `testdata/`，Go 解码再编码逐字段比对；空白/键序不比字节）；
- transport（server 2 + client 4 + broadcaster 7）：`internal/transport/*_test.go`；
- config（env 5 + TOML 严格性扩充）：`internal/config/config_test.go` 表驱动语料（正常/未知键/类型/range/append 语义/env 优先级/KAMA_CONFIG 独占）；
- eventbus/writer（4+6）：`internal/eventbus/*_test.go`；
- llm_provider 9 / loop 11 / runner 11 / context 10：`internal/llm/anthropic_test.go`（假服务器）+ `internal/agent/*_test.go`（假 Provider）；
- tool_registry+params 13 / builtin_tools 11 / invocation 6 / tool_retry 7：`internal/tools/*_test.go` + `internal/builtin/*_test.go`（临时目录；bash 用例打平台标记）；
- permission_policy 17 / permission_manager 14：`internal/permission/*_test.go`；
- budget 6 / compactor 6：`internal/compact/*_test.go`；
- trace_writer 5 / tracing_provider 4：`internal/trace/*_test.go`；
- task_model+manager 15（12+3）、skill_loader（builtin 找到/参数替换/frontmatter 有无/项目>全局）：`internal/task/*_test.go`、`internal/skills/*_test.go`；
- stdout_printer、tui_app 12：`internal/cli/*_test.go`、`internal/tui/*_test.go`；
- integration（ping 3 / s2_dual 3 / run_e2e / s4_session_ipc / s5_permission_flow 3）：L2+L3+L4 组合，其中真实 API 用例改走假服务器等价脚本。

质量门（对齐源 `verify-s0` 的强度换到 Go 工具上）：`gofmt -l` 零输出、`go vet ./...` 零、`go test -race ./internal/...` 全绿（Windows race 需评审时允许降级标注）、协议生成物校验（`make docs-check`：重新生成的 `docs/wire-protocol.md` 与已提交版本 diff 为空，对应源 `--check`）。

## 8. 前端移植规格

### 8.1 CLI（对应 `cli/main.py` 与 `cli/commands/`）

- 入口：`--version` 在加载配置**之前**处理，直出裸版本字符串（Go：先于 config 解析判断）；无子命令打印帮助并退出 1；其余命令先加载配置 + 初始化日志。
- `ping`：原生 TCP（不经 SocketClient 的打印层），`core.ping{client:"cli/<version>"}`、id 固定 `cli-1`、10s 超时；标准输出**精确** `pong server=<v> uptime=<n>ms latency=<n>ms`；连不上 stderr「error: core not running (host:port)」退出 1；RPC 错误「error: <code> <message>」。
- `chat`（无参数）：后台事件循环 + REPL（`bufio.Scanner` 读行，对应源 `run_in_executor(input)`；goroutine 读 stdin 时注意 Windows 取消——EOF/Ctrl-C 语义与源一致即可）。订阅 topics `[session.*, run.*, tool.*, llm.token, permission.*]`、scope global；启动即 `session.create{chat}` 并打印 `[session: <id>]`；提示符 `> `。打印器状态机：`llm.token` 行内直刷；`tool.call_started/finished` 打 `[tool] <name>`；`permission.requested` 打 `[permission] <tool>  <preview>` 并进入等待决策子状态——下一行输入按大小写不敏感映射 `{y:allow_once, a:always_allow, n:deny_once, d:always_deny}`（源 `_DECISION_MAP` 在 `chat.py:10-15`），非法输入提示并重问（不喂给会话）；`session.waiting_for_input` 打 `[waiting for input]` 后回到提示符。EOF/Ctrl-C → `session.close`；Ctrl-C 退出码 130。
- `run --goal <必填>`：订阅 `[run.*, step.*, tool.*, llm.token, llm.usage]`，发 `agent.run`，等 `run.finished`；非 success 退出 1。打印格式逐字对齐源 `StdoutPrinter`：`[run] <id>`、`[step N] planning...`、token 裸打、`[tool] <name> <params-json>`、`[tool] <name> ✓  <ms>ms`、失败走 stderr `[tool] <name> ✗  <error>`、`[step N] done`、收尾 `[run] <status>  <steps> steps  <elapsed>s`（一位小数）。
- `core status|start|stop`：status = TCP 能连上即 `running  (host:port)`（同探活语义）；start 时若已在跑打印 `already running`，否则找同目录的 `kama-core` 可执行文件拉起（输出丢弃，Unix `Setsid` 对应源 `start_new_session`；Windows 无等价会话概念，登记差异），pid 写入 `~/.kama/kama-core.pid`，打印 `started  pid=N  (host:port)`；stop 读 pidfile：不存在/进程已死则清理 pidfile，活则终止并打印 `stopped  pid=N`（Windows 无 `kill(pid,0)` 存活探针与 SIGTERM，Go 用 `os.FindProcess` + 平台化信号：`taskkill` 近似，行为细节在实现时以源语义「能停下来+打印一致」为准，差异登记文档）。
- `trace [run_id] [--layer ipc|event|llm] [--direction <dir>] [--raw] [--follow|-f]`：直读 `config.trace.file`（不经 IPC）；文件缺失 stderr + 退出 1；逐行解析跳坏行，layer/direction 精确相等过滤；`--raw` 原行直出；默认人读行格式 `HH:MM:SS.mmm  <direction:14>  <kind:13>  run=<run_id 前 8>  step=<n>  <summary>`（摘要规则 `trace.py:112-153` 按 kind 分治，逐分支搬运）；`--follow` 50ms 轮询文件尾（对应源轮询实现）。

### 8.2 TUI（对应 `tui/app.py` 1061 行）——Bubble Tea 状态机复刻清单

单屏三段布局（Header / 滚动日志区 / 输入框）保持不变，Textual 组件映射为 Bubble Tea model 状态：

| 源组件 | Go model 字段 / 行为 |
|---|---|
| `LLMStreamBlock`（逐 token 累加、终局一次性 Markdown 化） | `blocks []Block` 中 `LLMBlock{text strings.Builder, finalized bool}`；任何非 token 事件到达先对当前 LLM 块「finalize」（glamour 渲染为成品行），仅终局渲染、过程中纯文本直刷——此交互细节必须复刻 |
| `ToolCallBlock`（`_param_summary` 折叠摘要 + 状态 + 点击展开） | `ToolBlock{summary, status, elapsedMs, expanded}`；摘要规则表复刻：read/write/list→path（list 附 max_depth）、bash→command、note_save→content，其余取 params 前两项，72 字符封顶；`note_save` 成功文案为 `remembered`（源 `:106-107`）；展开态才显示全量 params JSON + output + elapsed；Bubble Tea 用鼠标消息或 `enter` 在选中块上切换（控件差异登记） |
| `PermissionBlock` + `PermissionSelect`（四选项、焦点在输入框前） | 权限挂起时以最高优先级抢占按键路由（**不再依赖焦点系统**——源端为此烧了大量 Textual 焦点调试日志 `:186-211`，Go 版在 `Update` 第一行判 `if pendingPermission != nil` 直接分发）；选项文案 `❯ ` 光标、上下/`j,k` 移动、回车确认、`y/a/n/d` 与 `1-4` 直选；resolve 态文案表复刻：`allowed (once)`/`always allowed`/`denied`/`always denied`/`timed out` |
| `SlashCompleteWidget` + `ChatTextArea` 的 SlashChanged | 输入以 `/` 开头且无空格时弹候选（条目 = `compact` + 技能列表，子串小写过滤、desc 截 60）；`↑↓/Tab` 移动、回车/Tab 选中、Esc 关闭；`Enter` 提交、 `Alt+Enter`/`Shift+Enter`/`Ctrl+J` 换行（Bubble Tea key 串逐项对齐，Windows 终端组合键差异在实现期实测登记） |
| App 级回退键处理（`on_key`） | Select 丢失焦点时仍能 y/a/n/d 响应——Go 版天然成立（按键先经权限分支） |
| 斜杠条目来源 | 本地技能加载器全量列表（注意：TUI 进程内直接读技能目录，与源一致，而非发 RPC） |

应用级行为：

- `--replay RUN_ID` 启动参数 → 订阅时带 `replay_from_run`（服务端回放历史事件走同一渲染管道；回放后仍是全新 chat 会话——源行为，勿改）；
- 连接管理：无限重连（间隔 2s）：connect 成功 → 起事件循环 → subscribe（topics 全集：`session.* run.* step.* tool.* llm.token llm.usage log.* permission.* context.* subagent.* skill.*`，scope global，可选 replay）→ `session.create{chat}` → 置就绪（header 绿、输入框启用）；断开 → header 红字 `disconnected, retrying...`、输入禁用；断线重连开**新会话**（旧会话在服务端成孤儿，UI 侧不恢复——复刻并注释）；
- 忙碌态：提交后清输入、禁用输入框、边框标题 `agent is working...`，靠 `session.waiting_for_input` 解禁并抢焦点；`session.closed` 置「断开」态；
- 事件渲染矩阵（`_handle_event_inner:846-1056` 逐项对齐）：`run.started` 灰字 `run <id> <goal≤96字符>`；`skill.invoked` 粗青 `/<name> <args≤80>`；`subagent.started/finished` 以 `┌─ <desc> <id8>` / `└─ ✓|✗ <desc> <elapsed>` 收边，tracking 期间抑制子的 `step.started` 与 `llm.usage`、子工具块左侧加 padding，而子 `llm.token` **不抑制**直接串流（三条怪癖全复刻）；`step.started` 打 `step N`（子 agent 跳过）；`run.finished` 绿 `✓ completed N steps` / 红 `✗ failed <reason> N steps`；`llm.usage` 打 `tokens in=.. out=.. cache=..` + 20 格 ctx 条（`█/░`，≥85% 红、≥70% 黄，子 agent 跳过）；`context.compacted` 青横幅；`permission.denied` 解析对应块并（若无其他 pending）拆除选择器恢复输入；`log.line` 按 level 着色；未知事件忽略；每事件自动滚到底（Go viewport `GotoBottom`），日志区无界增长（与源一致；虚拟化属后续优化）；
- Header：就绪绿 / 运行黄 / 断开红 / 连接中暗，附 `host:port` 与当前 `session_id`；`/compact` 为**客户端伪命令**：精确等于 `/compact` 且会话存在且非忙时发 `session.compact{focus:""}`，回执以横幅打 `summary=X saved=Y` 并重置 ctx 表；
- 线程模型：socket goroutine 只往 `chan tea.Msg` 投事件，所有 widget 状态变更只在 `Update` 内发生（纠正源端「socket 任务线程直改控件」的跨线程问题，行为等价）。

## 9. 构建与发布

- `Makefile` 目标对照源：`build`（三二进制到 `bin/`）、`test`（L1+L2+L3）、`integration`（L4 含子进程 e2e；网络真 API 用例改走假服务器，live smoke 单独开关）、`lint`（`gofmt -l`、`go vet`、可选 `staticcheck`）、`docs`（生成 `docs/wire-protocol.md`）、`docs-check`（生成物与提交物 diff）、`verify`（对位源 `verify-s0`：fmt 检查 + vet + 全测试 + docs-check）。当前落地状态：`build`/`test`/`lint` + `verify` 已实现；`verify` = gofmt + vet + go test + go test -race ./internal/... + go build ./cmd/... + Interop（C2 在 Windows 按源侧限制跳过）。`docs`/`docs-check` 依赖协议文档生成器（附录 A 的 `cmd/protocoldoc`/`internal/protocol/docgen.go`），尚未实现，延至 P9 收尾，避免空壳 target 造成假绿。
- 版本注入：`go build -ldflags "-X main.Version=0.0.1"`，默认回落常量 `0.0.1`（与源 `__init__.py` 对齐发版前）；wire 上的 `server_version`、CLI `--version`、MCP `clientInfo.version="0.1"` 三处各自独立常量，勿串扰。
- 交叉编译：`CGO_ENABLED=0 GOOS/GOARCH` 矩阵 windows/amd64、linux/amd64、linux/arm64、darwin/arm64；主开发机为 Windows，bash 工具与信号处理须以 Windows 用例为一等公民（CI 双平台：windows-latest + ubuntu-latest）。

## 10. 互通验收矩阵（阶段出口硬门槛）

| # | 组合 | 验证点 |
|---|---|---|
| C1 | Go core + 源 Python CLI（`ping`/`run`/`chat` 脚本路径，或 `interop` 探针复刻 `socket_client`） | ping 文案、agent.run 全程事件、session 会话周期 |
| C2 | 源 Python core + Go CLI/TUI | 同上反向；证明 Go 客户端帧处理（id/result/空结果 `{}`/kind 判别）与源一致 |
| C3 | Go core 读 Python 建的会话目录 | get_history 回放（含孤儿截断/截断规则）、notes 续写、compact 重写+`.bak` |
| C4 | Python core 读 Go 建的会话目录（若保留源环境验证） | meta/thread 字节形态互通 |
| C5 | 同一 `policy.toml` 两版互读 | always_allow 缓存命中、保存后排序/格式 diff 仅空白 |
| C6 | Go daemon 产出的 `events.jsonl` 喂给源 TUI 的 `--replay`（或其回放读取逻辑） | 事件字段名/类型/时间戳形态兼容 |
| C7 | 权限端到端 | allow_once 真执行、deny_once 真拦截、always_allow 二次免审、60s 超时拒绝、会话关闭解挂 pending（对位 `test_s5_permission_flow.py` 三用例 + 超时变体） |
| C8 | 重复实例 | 第二个 core 同端口启动 → 退出码 1 + 文案；`kama core start` 幂等打印 `already running` |

## 11. 实施计划（分期、工时与并行）

工时按一名熟悉 Go 的开发者全职估算（单位：人日）；TUI 与 CLI 因 prompt/渲染细节占比较高，给足余量。阶段间以接口冻结为并行前提。

| 阶段 | 范围（章节） | 出口门槛 | 估时 |
|---|---|---|---|
| **P0 基线冻结与接口定案** | 复测基线数字；抓协议 golden（Python 侧 model_dump 全量样本 + 一段录制流量）；抄 config 错误文案常量表；冻结 3.2 接口与目录布局；Anthropic 手写 vs SDK 一天 spike（D7）；仓库脚手架（go.mod、Makefile；CI 待 git 初始化后补） | golden 入库；接口评审通过；D1–D10 中阻塞项有决议。2026-12-11 已完成：golden 47 行、接口骨架可编译、D7 定为手写 stdlib（spike 测试通过） | 3–4 |
| **P1 协议+配置+传输（ping 竖切）** | 第 4、6 节全部；`protocol` 全类型；`transport` 服务/客户端/广播/回放；app 装配骨架只挂 ping | L1 对应测试全绿；C1/C2 ping 子集通过；`event.subscribe` 假事件广播可测。2026-12-14 已完成：golden 47 行全量往返、表驱动覆盖错误分层/回放双定位/5 类 trace/`result or {}`；客户端 parity 已补齐（EOF/ctx 清算 pending 且 watcher 释放、pre-Connect guard、IpcError 默认值与 error 键语义、RPC result 保留原始 JSON 字节；事件经 `DecodeRawEvent` 解码、number 为 float64，属 D1 语义兼容既有局限）；C1 真 Python 客户端驱动 Go core 通过；C2 在 Windows 因源 `app.py:278` 的 `asyncio.add_signal_handler` 不受支持而跳过（源码侧限制，POSIX 可跑，已接受）；gofmt/vet/test/race/build/Interop 全绿；`event.subscribe` 假事件广播已由 `internal/app/app_test.go` 端到端测试覆盖（测试经 `bus.Publish` 注入假事件，验证经 broadcaster → TCP → `SocketClient` 投递到 event handler；生产事件源仍由 P2+ 各模块接入） | 6–8 |
| **P2 LLM 层** | 第 5.5 节：types、Anthropic 流式/缓存/重试、假 SSE 服务器、TracingProvider、trace writer | llm_provider 9 + tracing 4 + trace 5 场景移植完成；重试/不重试分类表由假服务器实测锁住 | 5–7 |
| **P3 工具+权限+主循环** | 第 5.3、5.4、5.6、5.7 节（loop/context）：注册表、invocation 管线、9 工具、PermissionManager、Loop；fake Provider 驱动 run e2e | builtin 11 + invocation 6 + retry 7 + permission 31 + loop 11 + context 10 场景移植完成；bash 三次重试、超时不重试有用例 | 8–10 |
| **P4 Runner+会话+压缩+追踪装配** | 第 5.7 节 Runner、第 5.8 节会话/压缩、第 5.11 节：store/manager、compactor、agent.run 与 session.* 全方法接通 | runner 11 + compact 12 + session 相关集成（s4 场景）通过；C3 通过 | 6–8 |
| **P5 MCP+技能+Agent 配置** | 第 5.9、5.10 节：MCP 客户端/管理器/工具包装、skills 加载器、agents 加载器、子 Agent 工具与后台注册表、任务管理器接通 | 2026-12-16 已完成：`internal/mcp`（假 TCP+stdio 服务器握手/帧同步/坏行跳过/错误映射/管理器失败跳过）、`internal/skills`+`internal/agents`（embed builtin 资产、三级查找、frontmatter/TOML 怪癖）、`internal/subagent`（前台/后台/深度拒绝/agent_result 全分支/事件桥接）、task 语义补齐（缺字段文件跳过+依赖时间戳刷新），接入 Runner 注册顺序与 app 装配（MCP StartAll 早于监听、StopAll 收尾）；会话斜杠技能命令端到端产生 `skill.invoked`；`make verify` 全绿 | 6–8 |
| **P6 CLI** | 第 8.1 节全部命令与打印器 | stdout_printer 用例 + 五命令手工冒烟脚本通过；C8 通过 | 3–4 |
| **P7 TUI** | 第 8.2 节全量状态机、`--replay`、斜杠菜单、权限选择器、重连 | tui 12 测试移植通过 + 人工验收矩阵（第 8.2 节逐条勾对） | 8–12 |
| **P8 互通与加固** | 第 10 节 C1–C8 全矩阵；进程/平台边角（Windows 信号、bash 进程树超时 kill、64MiB 行、慢客户端）；竞态与泄漏（pending 权限图、后台子任务、MCP stderr goroutine）走查 | 矩阵全过；`go test -race` 绿；二进制体积/启动时间基线记录 | 4–6 |
| **P9 收尾** | `wire-protocol.md` 生成器、README、RUNBOOK 对照更新、发布矩阵构建、源仓库冻结声明（Python 代码归档只读） | `make verify` 全绿；双平台 CI 绿 | 2–3 |

合计约 **51–70 人日**（纯核心 P0–P5 约 34–45 人日；含 CLI/TUI/互通 P6–P9 约 17–25 人日）。若单人串行约为 11–14 周；按第 3 节工作包 {协议组(P1)、LLM 组(P2)、工具/权限组(P3)、会话组(P4)、MCP/技能组(P5)、前端组(P6/P7)} 以 2–3 人并行（P0 冻结后投入、P7 独立并行）可压到约 6–8 周，前提是 P0 接口与 golden 先行、禁止跨包直调实现细节协作。

依赖关系：P1 → P2 → P3 → P4（主链串行）；P5 的 MCP 客户端可与 P3 并行（接口为 `tools.Tool`）；P6 可在 P1 后独立启动（只依赖 transport 客户端接口）；P7 在 P6 之后但可与 P4/P5 并行（只依赖 protocol + client 接口）。

## 12. 决策清单（开工前评审，标注推荐）

2026-12-11 源码核实后分类：**已定 = 由源码事实或既有决议锁定，不再讨论**；**待拍板 = P1 开工前需人确认**。D1、D6、D9、D10、D11 已定；D2、D3、D4 按「先复刻后单独立项」执行，不在迁移中途改行为；D7 经 P0 spike 已定（见下）。2026-12-11 P1 开工前用户拍板：**D5 定为 P1 保 parity（每连接无界出站队列 + 顺序写），有界上限与满时策略留 P8 另议**；**真正待拍板仅 D8（TUI 框架，P7 阶段）**。

| # | 议题 | 选项与影响 | 推荐 / 状态 |
|---|---|---|---|
| D1 | 兼容深度 | (a) 语义兼容 + 字段序贴近；(b) 字节级（浮点 repr 等）。源码线协议序列化统一走 `model_dump_json()`（中文不转义），`ensure_ascii` 只出现在 CLI 手拼请求 `cli/commands/ping.py:34`，不是通用线协议属性；客户端均按 JSON 解析 | **(a) 已定** |
| D2 | 路径安全怪癖 | 只拦 `..`、绝对路径放行。改拦截为语义变更：合法的 Agent 绝对路径任务会开始被拒并回 `runtime_error` | 第一版复刻 (a)；P8 后以显式配置开关加严（b），默认仍放行并在 README 警示 |
| D3 | tool_result 截断走常量不走配置 | 修：`ReadMessages` 注入配置值，改动重启后历史形态 | 复刻常量优先；P8 以「行为变更」票据单独修并更新测试 |
| D4 | 会话重启重hydrate | 源现状：重启丢内存会话（`-32010`）。实现重hydrate 是纯增益但改变 `-32010` 可观察行为 | 复刻；P8 后单独立项 |
| D5 | 慢客户端策略 | 队列满时：阻塞发布（源语义）/ 断开该连接 / 丢事件并计数 | **已定（2026-12-11 用户拍板）**：P1 无界队列 + 每连接单 pump 顺序写，保 parity；慢客户端内存风险为已知代价，有界上限与满时策略留 P8 评审，C 矩阵届时加慢客户端用例 |
| D6 | EventBus 隔离与退订 | 源：无隔离、抛错中断。Go 加隔离与退订 | **加（良性差异）已定**，保留订阅序 |
| D7 | Anthropic 客户端实现 | 手写 stdlib vs 官方 SDK | **已定：手写 stdlib**。P0 spike（`internal/llm/spike_test.go`）证明 `bufio.Scanner` 行读 + `input_json_delta` 片段拼接 + `json.RawMessage` 可逐字保留中文 UTF-8 与 thinking 签名；手写对 §5.5 的 cache_control 双断点、仅首次发 token、三类传输错误重试、max_tokens=8192 硬编码有完全控制力，且避免 SDK 迭代带来的错误分类漂移。重试分类表已锁定：只重试连接重置/读失败/连不上的 `net.Error` 与 `io.ErrUnexpectedEOF` 类错误；HTTP 4xx/429/5xx 不重试（源 `provider.py:109` 的 `httpx.RemoteProtocolError/ReadError/ConnectError` 对应物）。 |
| D8 | TUI 框架 | Bubble Tea（推荐）vs tview（立即模式，事件驱动弱、Markdown/弹出层需自造） | **待拍板**：推荐 **Bubble Tea** |
| D9 | JSON 日志转义 bug | 修复为合法 JSON（键名不变） | **修复（日志非协议面）已定** |
| D10 | 版本号 | `src/kama_claude/__init__.py:1` = `0.0.1`；MCP clientInfo `"0.1"` 在 `mcp/client.py` 独立硬编码 | **事实已定**：wire 与 CLI 沿用 `0.0.1`，MCP `"0.1"`，发版策略另议 |
| D11 | 三二进制 vs 单二进制多面孔 | 三个 cmd 共用 internal（推荐，部署与源一致、core start 找同目录 sibling）；单二进制隐藏子命令省文件但 core start 需自定位 | **三二进制 已定** |

## 13. 风险与对策

| 风险 | 触发点 | 对策 |
|---|---|---|
| thinking 签名在 JSON 往返中被改坏（浮点/键序） | 5.5 节 | 全程 `json.RawMessage`；L4 假服务器回放含 signature 的流并断言二次请求体逐块相等 |
| SSE 分片边界（多字节 UTF-8、被截断的 `data:` 行、ping/error 事件） | 5.5 节 | 以 `bufio.Reader` 行读 + 推迟解码到完整行；假服务器脚本覆盖分片注入（按字节切分投喂） |
| 重试语义漂移（把 HTTP 429 也重试、或把文本重复广播） | `provider.py:98-115` | 分类表先由源代码用例与 spike 实测锁住；token 事件仅在尝试 1 发送前置 `if`，测试断言重试后无二次 token |
| Windows 进程/信号/路径语义差（bash shell 选择、core stop 的 `kill(pid,0)`、超时杀进程树、路径分量拆分） | 5.3、8.1 | 平台抽象层 `internal/platform`（shell 选择、存活探针、终止进程）；双平台 CI；bash 超时用进程组（Unix `SysprocAttr{Setpgid}`、Windows Job Object 或至少 `TerminateProcess` 直系进程）并在文档登记孙进程存活风险 |
| 权限 Future 泄漏/死锁（客户端断线、会话关闭、daemon 停机时 pending 悬挂） | 5.6 | pending 注册表统一由 `CancelSession` 与连接断开回调清理；停机流程先 `CancelAll("shutdown")` 再等任务；race 测试覆盖 |
| NDJSON 64MiB 大行内存与半包 | 4.3/4.4 | `ReadBytes` + 上限前置拒绝；分片写端测试（1 字节喂入） |
| TUI 与源 Textual 的键位/渲染差异被判为「不一致」 | 8.2 | 验收以行为矩阵（触发条件→可见结果）为准而非像素对照；组合键在 Windows Terminal 实测清单（Alt+Enter 等） |
| prompt 文案漂移（压缩六段模板、合成错误句、默认 system 语、权限拒绝句、`note_save` 提醒句） | 5.2/5.4/5.8 | P0 把上述字面量全部抄入 `testdata/prompts/` 并用常量引用，禁止在 Go 代码内自由改写；golden 比对原文 |

## 14. 验收标准（迁移完成）

1. `make verify` 在 Windows 与 Linux 双平台全绿；测试场景数 ≥ 268（源计数口径）且含 L4 假服务器 e2e 与 C1–C8 互通矩阵。
2. Go 版三二进制可独立驱动：`kama-core` 起服、`kama ping/run/chat/core/trace` 五命令行为与第 8.1 节逐项一致、`kama-tui` 通过第 8.2 节行为矩阵人工验收。
3. 互读验证：任选一个源版建好的会话目录，Go 版能 `get_history` 并续聊；互换 `policy.toml` 后 always 策略生效；同一 `config.toml` 两版启动行为一致（含错误配置的退出文案抽查 3 例）。
4. 无 Python 运行时依赖：`bin/` 三个可执行文件拷至无 Python 的干净目录可运行 ping 与会话冒烟（需要 Anthropic 时仅需 API key 环境变量）。
5. 偏离登记：D2/D3/D4/D5/D6/D9 等决议的最终形态写入 README 的「与 Python 版的已知差异」一节并有对应测试。

---

## 附录 A：源文件 → Go 文件映射总表

| Python（`src/kama_claude/` 前缀省略） | Go |
|---|---|
| `__init__.py`（version） | `cmd/*/main.go` 的 `Version` 变量 + `internal/version` |
| `core/app.py` | `internal/app/app.go` |
| `core/config.py` | `internal/config/config.go` |
| `core/logging_setup.py` | `internal/config/logging.go`（或 `internal/logging`） |
| `core/bus/envelope.py` / `commands.py` / `events.py` | `internal/protocol/{envelope,commands,events}.go` |
| `core/transport/socket_server.py` / `socket_client.py` / `ipc_broadcaster.py` | `internal/transport/{server,client,broadcaster}.go` |
| `core/events/bus.py` / `writer.py`，`core/runs.py` | `internal/eventbus/{bus,writer}.go`，`newRunID` 入 `internal/agent` |
| `core/llm/base.py` / `types.py` / `provider.py`；`core/trace/provider.py`（旧文档误写为 `core/llm/tracing_provider.py`） | `internal/llm/{provider,types,anthropic}.go` + `internal/trace/tracing.go` |
| `core/loop.py` / `runner.py` / `context.py` | `internal/agent/{loop,runner,context}.go` |
| `core/tools/base.py` / `registry.py` / `invocation.py` / `errors.py` | `internal/tools/{tool,registry,invoke,errors}.go` |
| `core/tools/builtin/*.py`（9 个文件） | `internal/builtin/*.go`（同名） |
| `core/permissions/policy.py` / `manager.py` / `storage.py` | `internal/permission/{policy,manager,storage}.go` |
| `core/compact/compactor.py` / `budget.py` | `internal/compact/{compactor,budget}.go` |
| `core/session/model.py` / `store.py` / `manager.py` | `internal/session/{model,store,manager}.go` |
| `core/memory/loader.py` | `internal/memory/loader.go` |
| `core/task/model.py` / `manager.py` | `internal/task/{model,manager}.go` |
| `core/mcp/client.py` / `server.py` / `tool.py` | `internal/mcp/{client,manager,tool}.go` |
| `core/agents/loader.py` + `builtin/*.toml` | `internal/agents/loader.go` + `assets/builtin/agents/*.toml`（原样拷贝） |
| `core/subagent/tool.py` / `registry.py` | `internal/subagent/{tool,registry}.go` |
| `core/skills/loader.py` + `builtin/*.md` | `internal/skills/loader.go` + `assets/builtin/skills/*.md`（原样拷贝） |
| `core/trace/record.py` / `writer.py` | `internal/trace/{record,writer}.go` |
| `cli/main.py` / `cli/commands/{ping,chat,run,core,trace}.py` | `internal/cli/{main,ping,chat,run,core,trace}.go` + `cmd/kama/main.go` |
| `tui/app.py` / `tui/__main__.py` | `internal/tui/{app,model,blocks,keys}.go` + `cmd/kama-tui/main.go` |
| `scripts/gen_protocol_doc.py` | `cmd/protocoldoc` 或 `internal/protocol/docgen.go` 生成 `docs/wire-protocol.md` |

## 附录 B：容易被漏的复刻细节清单（评审时逐项确认）

- [ ] `agent.run` 立即返回 `run_id`；`session.send_message` 同步等完——两条路径的时序差别（5.1）。
- [ ] `params.type` 不参与路由；`-32602` 永不发射；ping 不校验参数（4.2/4.3）。
- [ ] 服务端超限关连接、客户端超限丢行（不对称）；回放「先回放后订阅」存在丢事件窗口（4.3/4.4/4.6）。
- [ ] `llm.token` 仅首次尝试发送；cache_control 只打在最后一个工具上；`context_pct` 只用 input 字段（5.5）。
- [ ] bash 失败最多真执行 3 次；超时不重试；外层 120s 与 bash 内层 `timeout` 上限同为 120s 时的竞争结果（5.4 + 5.3）。
- [ ] outside-cwd 命中时即使会话级 always_allow 也不免审；`auto_allow` 不发 `permission.granted`，`auto_deny` 不发 `permission.denied`（5.6 与 invocation 的发布条件需联动测试）。
- [x] 技能原始 `/cmd` 文本进 thread；未知斜杠命令不报错；`/compact` 是 TUI 本地伪命令而非服务端技能（5.8、8.2）。
- [x] 子 Agent 的工具事件桥接回父总线，子 `llm.token` 在 TUI 不抑制、子 `step.started/usage` 抑制；profile.model 不生效；MCP 工具不下放给子（5.10、8.2）。P5 Go 侧已实现桥接/profile.model 不生效/MCP 不下放；TUI 抑制规则属 P7 验收。
- [ ] Compactor 丢弃 thinking、摘要失败不动历史、成功产出 `summary_<ts>.md` 与合成二元组（5.8）。
- [ ] `mcp.servers` 多文件 append；`KAMA_CONFIG` 独占模式；`.env` 先于一切加载（6.2）。
- [ ] `events.jsonl` 每条刷盘；cwd `runs/` 与 `~/.kama/sessions/*/runs/` 双定位回放（4.6、5.11）。
- [ ] `trace_permission_flow.py` 不迁移（其职责由 `test_s5_permission_flow.py` 的 Go 等价用例覆盖），源脚本仅作 C7 的参考探针。
