# custom 分支 · 视频 URL 与镜像发布

基于官方 v0.2.33，在 OpenAI 分组的非流式 `POST /v1/responses` 中支持一个 HTTPS MP4 链接。`video_url` 是本项目的扩展。

| 输入 | 完整 MP4 的传输路径 | 单片上限 |
| --- | --- | --- |
| 原有 `POST /v1/files` + `file_id` | 客户端 → Sub2API → 上游，原有删除接口保留 | 32 MiB |
| 公网 HTTPS 函数中转 | 媒体站或 NAS → veFaaS 临时文件 → OpenAI 文件存储，仅直连 OpenAI OAuth | 无固定中转大小限制 |
| 旧版普通 HTTPS 直链（未启用公网中转时） | 媒体站 → Sub2API 临时文件 → 上游，支持 OAuth 和已启用桥接的 API Key | 32 MiB |
| 已配置的 TOS 签名链接 | TOS → veFaaS → OpenAI 文件存储，仅直连 OpenAI OAuth | 无固定中转大小限制 |
| 已授权分组的 TOS 无签名链接 | veFaaS 用函数角色读取私有对象，再复用相同上传流程 | 无固定中转大小限制 |

### 大文件与部署顺序

火山中转的同步和异步 URL 请求都按实际字节数向上游申请上传，不预设单片大小上限。TOS 采用分块流式传输。普通公网文件仍需在函数临时盘上完整校验，临时空间不足返回 507（`video_relay_storage`）。上游或旧版函数拒绝文件大小时可能返回 413（`file_too_large`）。上游接收能力、单次传输时限、临时盘可用空间和 MP4 结构校验仍然有效。异步仅解除对客户端长连接的依赖，不能延长函数执行时间。文件越大，流量及运行费用可能越高。

上线时需要同时更新应用镜像和 [veFaaS 代码包](../deploy/vefaas/README.md)，协议与密钥不变。先更新 Sub2API，再更新函数，最后用测试对象验证。仅更新一端，旧端仍可能拒绝超过 256 MiB 的文件。原本机上传和非中转下载仍保留资源配额。

## 异步视频理解

走 CDN 或预计耗时较长时，使用以下两步。同步接口 `POST /v1/responses` 仍可用。

1. 将与同步接口相同的单视频 JSON 提交到 `POST /v1/video/tasks`，保持 `stream: false` 和服务端 `video_read`。接受同组的 `video_url` 或本实例暂存的 `file_id`。不要加 `background: true`。返回 HTTP 202，包含 `task_id`、`status`、`poll_url` 和 Unix 秒时间戳 `expires_at`。
2. 使用同一 API Key 每 5 秒查询一次 `GET /v1/video/tasks/{task_id}`。排队时状态为 `queued`，执行中为 `processing`，两者均继续轮询原任务，无需重复提交。完成后读取 `result.output_text`、`result.video_reads`（起止秒数）和 `result.usage`。失败时状态为 `failed`，检查 `error.code` 和 `error.http_status`。HTTP 200 仅表示查询成功。不存在、过期或无权查看的任务返回 404。

```sh
# request.json 使用下方同步请求的正文。每次新任务生成一个 ID，网络重试沿用相同 ID 和原始正文。
request_id=$(uuidgen)
curl -fsS "$BASE_URL/v1/video/tasks" -H "Authorization: Bearer $SUB2_KEY" \
  -H "Idempotency-Key: $request_id" -H 'Content-Type: application/json' --data-binary @request.json
# TASK_ID 填上一步的 task_id
curl -fsS "$BASE_URL/v1/video/tasks/$TASK_ID" -H "Authorization: Bearer $SUB2_KEY"
```

仅在 URL 功能开启、配置非空基础分组名单并接入 Redis 时注册接口。自动开放模式覆盖后续新建的 OpenAI 分组。按用户、Key 和分组隔离。结果从提交起保留 24 小时。同一 `Idempotency-Key`（最长 128 字节）和相同正文在记录有效期内复用任务，正文不同返回 409。不带此请求头会创建新任务。查询不重复推理，异步处理沿用同步计费。失败也可能产生部分用量。

使用同一 Redis 的实例共享视频并发。默认全站 32、每组 16、每把 Key 8，仍受原有账号、用户、可用内存及上游服务限制。火山中转不占本机下载配额。签名 URL 的有效期要覆盖排队和传输。

- 执行名额用满时，异步接口返回 HTTP 202、任务 ID、`status: queued` 和 `Retry-After: 5`。调度器每秒检查空位，优先执行最早符合条件的任务，跳过达到上限的分组和 Key。最多等 30 分钟，超时标记 `queue_timeout`。开始执行后单独计算 15 分钟处理预算，排队后启动的任务带 `started_at`，单位为 Unix 秒。
- 等待上限为全站 256、单组 128、单 Key 64 个，待执行请求密文总计不超过 64 MiB。该预算只计算任务请求，不含视频文件。队列满时返回 HTTP 429、`video_queue_full` 和 `Retry-After: 5`，稍后使用原提交编号及正文重试。已受理任务的幂等重试不会重复排队。
- Redis 只在排队期间保存加密的请求体和必要的来源信息，取出时删除。队列密钥从实例共用的 JWT 密钥派生，请保持一致。不会将 API Key 原文或 Cookie 写入队列。出队时复核用户、分组及 Key，再经过原来的鉴权和计费流程。变更密钥、撤销授权、链接过期可能导致排队任务失败。
- URL 任务排队期间可由其他实例接手。旧的 `file_id` 文件在上传实例内存中保留 15 分钟，只由该实例执行，请等结果返回后再删除文件。部署前等已受理任务完成。执行中意外退出不会重复推理，执行开始约 16 分钟后会显示 `execution_interrupted`。Redis 数据丢失或提前淘汰会导致任务、结果和去重记录丢失。

## 30 / 60 FPS 视频与抽帧

使用直连 OpenAI OAuth 视频桥接时，上传原片即可。同步和异步共用同一套采样逻辑。**原片帧率**说明每秒有多少帧，**采样率**表示每秒希望交给模型多少帧。普通场景省略 `sampling_fps`，由模型根据问题选择时间范围和采样率。针对体育、快速转场等短片，可以在已有工具定义中指定目标采样率。

```json
"tools": [{"type": "video_read", "execution": "server", "sampling_fps": 60}]
```

- `sampling_fps` 是可选数字，范围 0.01 至 60，仅适用于 OAuth 视频桥接。直接中继上游 API Key 的账号不支持这个扩展。传给模型的工具仍只有开始时间、结束时间和帧率三个参数。可在问题里明确需要检查的时间段，例如「请重点检查 0 到 2.6 秒的动作变化」。模型选择的区间可能只覆盖原片的一部分。
- 一次模型工具调用可以分成多个连续的半开区间，每批最多 12 帧。先按目标帧率分批，达到批次或容量预算时，会降低后续采样率以覆盖剩余时间范围。自动模式每次工具调用最多 5 批（60 帧）。指定采样率可以一次使用剩余的全部批次。两种模式均最多 4 轮工具调用，整条任务最多 15 批（180 帧），抽取的图片数据合计最多 16 MiB。已取画面的平均体积用于预估后续容量，突增仍可能触发容量限制。
- 例如读取 0 到 2.6 秒，30 FPS 计划取 78 帧，60 FPS 计划取 156 帧。读取 60 秒时，即使指定 60 FPS，受 180 帧上限影响，整段平均最多每秒 3 帧。上游实际返回量可能更少。分批不会为每批再调用模型，但更多图片会增加等待时间和模型输入费用。
- 同步查看 `output` 中的 `video_read_call`，异步查看 `result.video_reads[]`。`frames.count` 是该轮实际取帧数，`frames.requested_fps` 是目标，`frames.fps` 是最近一批采用的采样率。`frames.batches[]` 列出各批起止秒数、目标与采用的 FPS、计划数 `planned`、实取数 `count`、累计帧数 `total` 和任务内批号 `batch`。同一时间段重复读取会分别计数。
- 视频任务详情显示最近一批采样和累计帧数。排查时按任务 ID 搜索应用日志。日志不写入签名 URL、画面、问题、模型原文或原始工具报错。历史任务没有这些额外数据。

| 错误码 | 检查项 |
| --- | --- |
| `video_tool_missing` / `video_tool_protocol` / `video_tool_arguments` | 模型未调用工具、工具调用不完整或时间和帧率参数无效 |
| `video_tool_limit` | 模型在读取次数用尽后继续请求读取 |
| `video_no_frames` | 首次读取无画面，检查视频轨和起始位置 |
| `video_frame_read_failed` | 取帧工具失败或返回的帧数据无效 |
| `video_frame_budget` / `video_memory_limit` | 画面容量或共享工作内存不足，缩短范围或降低采样率 |
| `video_model_response` / `video_inference_failed` | 模型响应格式不正确、推理请求或读取失败 |
| `video_upstream_error` / `video_tool_unsupported` | 上游 HTTP 请求失败或该账号不支持视频工具 |

首次无画面不返回猜测答案。已取到画面后遇到明确的空帧结果按片尾处理，其他中途错误直接结束任务，不重放付费推理。

离线验收可在 `backend` 下执行 `go test -tags=video_ffmpeg -run '^TestVideoSamplingFFmpeg$' -count=1 -v ./internal/pkg/openaivideo`。需要本机有 FFmpeg，按时间段解码合成的 30 和 60 FPS MP4，逐帧对比连续解码结果。该测试不访问上游服务。

## 自动开放给 OpenAI 分组

在 Sub2API 挂载的私有 relay JSON 中增加 `"public_all_openai_groups": true`，同时保留非空的 `GATEWAY_CODEX_VIDEO_URL_GROUP_IDS` 和原来的 `iam_rules`。先发布支持此选项的火山函数，再切换应用。旧配置省略该选项时继续使用原白名单。

- 已认证且分组平台为 OpenAI 的 Key 可使用公网 HTTPS、已放行 TOS 主机的有效签名 URL 和异步任务，包括之后新建的组。实际视频中转仍需组内可用的直连 OAuth 账号并启用视频读取桥接。平台、分组、用户和 Key 均取自认证结果。复合平台、未绑定和不匹配的分组不能使用此授权。
- 网关在加密的公网任务中声明 OpenAI 平台和实际分组，函数继续检查公网地址和每次跳转。签名主机列表、私有 IAM 规则和密钥分开处理。无签名 TOS 必须同时命中显式分组 ID、网关 IAM 规则及函数 IAM 规则，不能通过公网或过期签名回退。只给可信的自用组开放此权限。
- 示例：将显式名单和 IAM 规则均限制为 14，渠道商组无需逐个添加。要停用自动开放，删除该选项或改为 false 后重启应用。原 `public_group_ids` 和显式分组名单继续生效。

## 视频任务后台和渠道商并发

进入管理后台的 **视频任务**，路径为 `/admin/video-tasks`。需要启用视频 URL 且已连接 Redis。页面每 10 秒刷新一次，可以暂停。按状态、分组、任务 ID 片段或完整数字 Key ID 筛选。点击任务可以查看来源类别、提交时间、最后处理阶段、耗时、视频大小、用量和错误。详情不提供原视频、签名链接、Key 明文、问题或回答。同步请求的任务 ID 只用于运维查询，客户端仍使用原同步响应。

失败任务的管理员弹窗显示失败阶段、网关 HTTP 状态和错误码。可用时还会显示最后一次尝试的上游账号 ID、上游 HTTP 状态和可复制的 Request ID。抽帧失败时可对照失败批次、时间范围、采样率和实际帧数。

展开「原始报错（已脱敏）」可查看网关、视频工具或上游服务的错误消息片段。服务端仅保留诊断词，屏蔽未知内容，遇到凭据、链接或用户输入标记时丢弃后文。仅在失败时写入 Redis 管理员任务记录，沿用 24 小时有效期，不写入公开任务结果。历史记录、未提供消息或脱敏后没有可用文字的任务会提示没有可展示的原始报错。

- 统计范围为上线后最近 24 小时内最多 1,000 条新受理的任务及仍在运行和排队的任务。已结束任务用于计算成功率和平均耗时。视频大小是已识别的原片大小，不是云流量账单。费用来自实际结算回写，暂未收到数据时显示横线。拒绝受理的请求不计入任务成功率。原来的异步任务查询不受新索引影响。
- **并发设置** 支持全站上限、分组和 Key 默认值，以及按分组 ID 和 Key ID 单独覆盖。各值可设置为 1 到 32。每个请求同时受三层限制，覆盖只替换对应层的默认值。给渠道商绑定独立分组更方便统一限制多把 Key。恢复默认会删除单项覆盖。调整立即影响新请求，正在执行的请求不受影响。
- 同步 `/v1/responses` 视频和异步 `/v1/video/tasks` 共用并发，异步内部调用只占一份。普通对话、上传和查询不占视频名额。同步接口满额仍返回 HTTP 429 及 `Retry-After: 5`，错误码为 `video_task_capacity`、`video_group_capacity` 或 `video_key_capacity`。
- 规则持久保存在 Redis 的 `video:ops:v1:limits`，不设置过期时间。部署升级应保留 Redis 数据并启用持久化。清空或淘汰该配置会恢复默认值。Redis 不可用时新的视频请求会被拒绝，避免失去并发保护。异常退出时并发占用最长约 16 分钟后释放。监控不重放模型请求。
- 仅管理端可访问 `GET /api/v1/admin/video-tasks` 和 `PUT /api/v1/admin/video-tasks/limits`，写入示例为 `{"scope":"groups","id":14,"limit":4}`。单项覆盖使用 `groups` 或 `keys`，恢复默认传 0。默认值使用 `global`、`group` 或 `key`，ID 为 0。不要填写密钥字符串。

## 火山 TOS 整片中转

先按 [部署说明](../deploy/vefaas/README.md) 准备私有配置。把它只读挂载到容器，允许应用用户读取。保留原有账号或渠道的 `video_read` 权限，关闭该 OAuth 账号的自动透传。只开放 TOS 时使用以下持久化环境变量，把 42 换成实际分组。保留挂载和环境变量，后续只替换镜像即可。

```dotenv
GATEWAY_CODEX_VIDEO_URL_ENABLED=true
GATEWAY_CODEX_VIDEO_URL_GROUP_IDS=42
GATEWAY_CODEX_VIDEO_RELAY_CONFIG=/run/secrets/relay.json
```

业务后端对单个私有 MP4 签发短时 HTTPS GET URL，放入下方示例的 `video_url`。优先签发函数同地域的内网地址。签名需允许 Range、If-Match 和整片 GET，预留排队与重试时间。不能把已签名的公网域名直接改成内网域名。勿把签名链接放在提示词、工单、访问日志或 Git 仓库中。

1. 函数分段检查大小、ETag 和视频轨。Sub2API 使用选中账号申请 `file_id` 和一次上传所需的签名地址。
2. 函数按 ETag 读取整片，边读边向签名目标 PUT，每块 256 KiB。Sub2API 仅发送加密的控制消息，函数不接收账号登录凭证或桶密钥。上传失败时不回退到本机下载。
3. Sub2API 验证回执后再确认上传，复用同一账号完成视频读取和问答。模型按需查看画面，网关仍有工具返回帧、推理和文本流量。理解接口返回文字、工具记录及用量，不生成新视频。

普通 URL 的主机列表与中转名单独立。启用中转后，标准 TOS 桶域名必须匹配中转名单并通过签名或下述 IAM 校验，普通下载的通配符或重定向不能绕过。内网 TOS 域名始终禁止从 Sub2API 直接下载。中转需要明确配置分组，否则启动失败。预检或签名错误检查 `invalid_video_source`、`invalid_video_url`，超限返回 413。设置 `GATEWAY_CODEX_VIDEO_URL_ENABLED=false` 并重启可停用 URL 通道，原上传接口不受影响。

### 可选的无签名 TOS URL

沿用同一个请求，设置 `video_url` 为标准桶域名的 HTTPS 对象地址，例如 `https://example-bucket.tos-cn-beijing.volces.com/clips/demo.mp4`。路径支持中文和空格，建议对各路径段做一次 URL 编码。仅支持以 `.mp4` 或 `.MP4` 结尾的对象。不要附带查询参数、片段、路径跳转、编码斜线或二次编码。

权限默认关闭，需同时满足以下条件。

- 服务器根据认证后的用户 Key 获取分组 ID。该 ID 必须在 `GATEWAY_CODEX_VIDEO_URL_GROUP_IDS` 中，客户端不能自行指定。
- 应用和函数都要配置独立的 `iam_key`、匹配分组和桶的 `iam_rules`。固定桶使用精确主机名。可选的 `owner_id` 模式由北京函数在线核验桶归属，自动接受本账号新增的桶，需要额外的 `tos:ListBuckets` 权限。可限制到某个前缀或单个文件。[函数角色、规则与验证命令](../deploy/vefaas/README.md)
- 仅诊断的 `verify_only` 规则不能用于问答。网关拒绝越权的无签名地址时返回 403 和 `video_iam_denied`，不会去选择账号。带查询参数的地址只能走原来的签名分支，失效时不会切换成 IAM。

同组用户共享组内授权范围。隔离多租户时按分组分别指定桶或目录，避免给普通用户所在分组授权整个业务桶。

## 可选的公网 HTTPS 函数中转

仅按名单开放时，在同一份私有中转配置增加 `"public_group_ids": [42]`，示例 ID 换成内部视频组。应用的 URL 分组也必须允许该组。按[函数发布说明](../deploy/vefaas/README.md)先发布函数，再更新应用。功能默认关闭。开启后非 TOS 视频只通过函数读取，失败不会改走应用服务器。原 TOS 分支独立校验，不允许用通用公网入口绕过它。

`video_url` 可以是 CDN、对象存储或 NAS 的公网 HTTPS 文件地址，允许有效签名参数和显式 HTTPS 端口，支持最多三次 HTTPS 跳转。需要可验证的 TLS 证书和直接返回的 MP4 字节，不能依赖浏览器登录、Cookie、页面脚本或额外认证头。保留查询参数，非 ASCII 域名请用 Punycode。客户端和反代应允许较长的非流式请求。外部源必须允许重复 GET，临时地址需覆盖预检与实际取片。

## 旧版可选的普通公网直链

先确认测试分组原有的文件上传和视频读取正常。OAuth 账号需要支持视频工具并关闭自动透传。API Key 账号需要单独启用视频读取桥接，上游需要支持 Files、Responses 和服务端 video_read。URL 功能默认关闭，已有账号开关不受影响。

在现有配置的 `gateway` 节点中合并以下字段。把示例域名和 42 换成可信的媒体域名及测试分组 ID。

```yaml
gateway:
  codex_video_url_enabled: true
  codex_video_url_allowed_hosts: ["media.example.com", "cdn.example.com"]
  codex_video_url_group_ids: [42]
  codex_video_url_temp_dir: ""
```

也可使用容器环境变量，改完需让应用重新加载启动配置。不要同时添加两个同名 YAML 节点。

```dotenv
GATEWAY_CODEX_VIDEO_URL_ENABLED=true
GATEWAY_CODEX_VIDEO_URL_ALLOWED_HOSTS=media.example.com,cdn.example.com
GATEWAY_CODEX_VIDEO_URL_GROUP_IDS=42
```

- 域名精确匹配，默认空列表禁止下载。重定向的目标域名也要配置。显式设置 `["*"]` 允许任意符合公网检查的主机，建议限制在自己管理的 CDN。只支持 HTTPS 443，最多 3 次重定向，不带客户端 Cookie 或认证头。短时签名链接需在网关获取文件时有效。
- 分组列表留空时，所有通过原有桥接检查的分组均可使用。要限制试用范围请明确配置分组 ID。
- 临时目录默认为系统临时目录。可通过 `GATEWAY_CODEX_VIDEO_URL_TEMP_DIR` 指向已存在、容器用户可写的磁盘目录。不要放在内存盘或公开静态目录。Linux 上临时文件在创建后立即解除目录关联，通过打开的文件描述符读取，结束时关闭。
- 单片 32 MiB，每实例最多同时下载 8 个、每用户 2 个。每实例临时空间预算 256 MiB，每用户 64 MiB。每次先预留 32 MiB，下载后按文件大小结算，最少保留 1 MiB。总下载超时 120 秒，读取空闲超时 30 秒。网络和推理都需要时间，反代及客户端超时应覆盖整个请求。
- 关闭 URL 开关只影响直链入口。普通文本、图片、原来的 Files 上传方式仍保留。上传和提问跨多个实例时，旧 Files 流程仍需连接同一实例。

## 请求示例

将下方域名换为隔离测试网关与测试文件。使用测试分组的 Sub2API 用户 Key。真实推理会计费。不要将带签名的链接或 Key 提交到仓库或写进日志。

```bash
curl -sS --fail-with-body "https://gateway.example.com/v1/responses" \
  -H "Authorization: Bearer $SUB2_KEY" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "model": "gpt-6.3-astra",
  "stream": false,
  "tools": [{"type":"video_read","execution":"server"}],
  "input": [{"role":"user","content":[
    {"type":"input_video_reference","execution":"server","video_url":"https://media.example.com/demo.mp4"},
    {"type":"input_text","text":"描述第 1、3、5 秒的画面。"}
  ]}]
}
JSON
```

使用旧入口时，只把 `video_url` 换成 `"file_id": "file-..."`，文件 ID 需来自同一个用户 Key 的上传结果。两字段互斥。单次仅支持一个视频和一个服务端视频工具，禁止 background、流式回答和会话续传。这个扩展没有改动 Chat Completions 的输入协议，也没有增加音轨识别。成功时检查 `status`、`output` 中的 `video_read_call` 以及回答内容。

收到 `video_url_disabled` 先检查 URL 开关、分组和桥接权限。遇到 `invalid_video_url` 检查协议、域名和重定向。下载失败不会换 OpenAI 账号重试，上传前切号复用已校验的临时文件。

## 跟踪上游正式版

本 fork 的默认分支 main 仅提供每日同步入口 `.github/workflows/daily-upstream.yml`，按北京时间 09:23 计划执行，实际开始时间可能延后。入口调用 custom 的 `sync-upstream.yml`。仅接受官方最新已发布的稳定版本 `v主.次.修订`，跳过草稿、预发布、已包含或已建过 PR 的版本。手动运行默认只检查。

新版本会建立 `sync/upstream-vX.Y.Z` 分支，向 custom 提 PR，复用只读 CI 在候选提交上运行测试。专用工作流保留本 fork 的 Actions 文件，官方工作流变更在 PR 中提醒，需单独检查。发生内容冲突时只开草稿 PR，解决冲突后再测试。不要 squash 同步 PR，使用 Create a merge commit 保留正式版历史。机器人不审批、不自动合并、不创建构建标签、不部署。检查 PR 描述中的运行链接，GitHub 的常规机器人 PR 检查还可能要求人工批准。

## 测试与手动构建

在仓库根目录执行。路由测试使用模拟下载源和上游，不需要生产凭证。

```bash
(cd backend && go test -race -count=1 -tags=unit ./internal/pkg/openaivideo ./internal/pkg/videorelay)
(cd backend && go test -count=1 -tags=unit -run 'VideoRead|VideoURL|VideoRelay|TestCustomImage' ./internal/config ./internal/service ./internal/server/routes ./internal/handler)
```

保持 main 跟踪官方，自己的改动合入 custom。正式发布前在临时分支合入核对过的官方正式版标签，保留合并提交。核对数据库迁移和自定义功能后，再合入 custom。仅推送 custom 不会发布镜像。手动给已推送且验证过的提交打独立构建标签。

```bash
git fetch --no-tags origin
git switch custom
git merge --ff-only origin/custom
git merge-base --is-ancestor HEAD origin/custom &&
  git push origin "HEAD:refs/tags/ct-image-$(git rev-parse --short=12 HEAD)"
```

在 GitHub Actions 的 **Custom image** 查看完整镜像名与 digest。每次运行都有唯一版本，已存在的标签可直接在 Actions 中重跑。工作流只发布 `ghcr.io/bilbilmyc/sub2api` 的 Linux 双架构镜像（`linux/amd64`、`linux/arm64` 共用一个标签，拉取时自动匹配），不覆盖 latest，不执行部署。若包为私有，拉取需要相应 GHCR 读取权限。不要推送 `v*` 标签来触发这个工作流。定制镜像只保留官方版本提示，升级和回退都通过替换自己的镜像进行。
