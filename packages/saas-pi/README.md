# 设备端 Pi 对话

设备端 `saasagent` 向 `saaspi.New` 传入当前设备的租户私有目录。平台先核对账号、设备登记和管理会话，设备再校验 provider 与模型。Agent 的工作区授权应始终排除设备状态目录。

## 构建与分发

在仓库根目录使用 Node.js ≥ 22.19 和 Go 1.27.1。先生成 worker，再编译 `cmd/xmesh-saas`。同一份 JS 可用于全部 Go 交叉编译目标。

```sh
rtk npm --prefix packages/saas-pi ci --ignore-scripts --no-audit --no-fund
rtk npm --prefix packages/saas-pi run build
rtk env XMESH_PI_REQUIRE_BUNDLE=1 go test -mod=readonly -count=1 -race ./internal/saaspi
```

如需在短路径执行 Mach-O，将 `node_modules/@esbuild/darwin-<arch>/bin/esbuild` 复制到私有 `/tmp` 子目录，用 `ESBUILD_BINARY_PATH` 指向该副本，并把 `GOTMPDIR` 指向该目录。

构建将 [Pi Agent SDK](https://www.npmjs.com/package/@earendil-works/pi-agent-core) 和 [Pi AI](https://www.npmjs.com/package/@earendil-works/pi-ai) 的两个适配器打成 `internal/saaspi/assets/worker.cjs.gz`。该文件由 Git 忽略，Go 自动内嵌。仅源码构建可通过编译，缺少内嵌文件时对话返回 `ErrWorker`。发布测试设置 `XMESH_PI_REQUIRE_BUNDLE=1` 可让缺包直接报错。`TestEmbeddedPi` 运行实际内嵌脚本，以本机 HTTP 模拟服务检查请求和多轮历史。

目标设备需有同平台 Node.js ≥ 22.19。优先使用 `xmesh-saas` 可执行文件同目录的 `node` 或 `node.exe`，其次使用设备服务的 `PATH`。安装目录和 `PATH` 仅允许可信本地管理员或服务所有者写入。运行时只需 Go 程序和 Node.js，worker 每轮从内嵌资源解压到私有目录，退出后删除。使用随包 Node.js 时一并分发对应的许可文件。

## 模型与凭据

凭据由设备服务的环境注入。仅向该服务提供允许此设备访问的 provider 密钥。更新环境后重新启动设备服务。远端配置只接受下表标识与模型名。缺少设备凭据时可以保存模型，调用 `Chat` 返回 `ErrNotConfigured`。

| provider | 设备环境变量 | 服务 |
| --- | --- | --- |
| `local` 或 `openai-compatible` | `XMESH_PI_LOCAL_BASE_URL`、`XMESH_PI_LOCAL_API_KEY` | 回环上的 OpenAI Chat Completions |
| `openai` | `XMESH_PI_OPENAI_API_KEY` | OpenAI Chat Completions |
| `anthropic` | `XMESH_PI_ANTHROPIC_API_KEY` | Anthropic Messages |
| `google` | `XMESH_PI_GOOGLE_API_KEY` | Gemini OpenAI 兼容接口 |
| `deepseek` | `XMESH_PI_DEEPSEEK_API_KEY` | DeepSeek |
| `openrouter` | `XMESH_PI_OPENROUTER_API_KEY` | OpenRouter |
| `xai` | `XMESH_PI_XAI_API_KEY` | xAI |
| `groq` | `XMESH_PI_GROQ_API_KEY` | Groq |
| `mistral` | `XMESH_PI_MISTRAL_API_KEY` | Mistral |
| `qwen` | `XMESH_PI_QWEN_API_KEY` | 阿里云百炼中国内地兼容接口 |
| `moonshot` | `XMESH_PI_MOONSHOT_API_KEY` | Moonshot 中国区 |

云端地址见 [provider.go](../../internal/saaspi/provider.go)。模型需支持对应接口和流式文本。模型 ID 最多 160 字节，可含字母、数字、点、下划线、连字符，分段可用 `/` 或 `:`，每段以字母或数字开头。

## 回环联调

设备进程环境设置 `XMESH_PI_LOCAL_BASE_URL=http://127.0.0.1:11434/v1` 和 `XMESH_PI_LOCAL_API_KEY`。免鉴权模拟服务也应设置独立的随机测试值。地址支持 HTTP 或 HTTPS，主机限回环 IP 或 `localhost`，路径填写 API 根路径。设备拒绝重定向。密钥仅通过子进程标准输入传递给选定适配器。

| 管理动作 | `input` | 成功的 `result` |
| --- | --- | --- |
| `pi.configure` | `{"provider":"local","model":"mock-chat"}` | `{"ok":true}` |
| `pi.chat` | `{"text":"你好"}` | `{"text":"收到"}` |
| `pi.reset` | `{}` | `{"ok":true}` |

模拟服务接收 `POST /v1/chat/completions`，检查 Bearer 头、`model`、`messages`、`stream: true` 和 `max_tokens: 2048`。返回 `Content-Type: text/event-stream`，每个事件后保留空行。

```text
data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"role":"assistant","content":"收到"},"finish_reason":null}]}

data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

```

设备串行处理同一目录的写操作，等待和推理共用 75 秒预算，并遵循更早的调用方截止时间。输入上限 16 KiB，回复上限 2,048 tokens 和 32 KiB，解码后的上游流上限 2 MiB。仅接收正常结束的非空文本。工具集为空，工具调用、错误、截断、超限和取消的轮次均丢弃。

模型选择与最近 12 轮、合计最多 64 KiB 的完整问答明文存于 `<租户目录>/pi/session.json`。Unix 目录为 `0700`，文件为 `0600`，Windows 采用私有目录 ACL。重置保留模型，换模型或 provider 清空历史。更换本地主机端点后，下一次请求从新对话开始。API Key 和上游错误正文不写入状态。清空只影响设备保存的对话，已发送的内容受所选服务的保留策略约束。
