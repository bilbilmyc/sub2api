# 业务监控一期

管理员进入 **业务监控**（`/admin/traffic-monitor`）。此功能只采集、展示和告警，不改账号调度、并发限制、计费或视频任务状态。沿用现有 Redis 和管理员权限，不需要数据库迁移。

## 先看哪些数字

- **实时请求**每 3 秒刷新，支持暂停。可选 5、15、60 分钟，按分组筛选。搜索框支持用户 ID、Key 数字 ID、账号、模型、客户端请求 ID 和视频任务 ID。勾选「超过 30 秒」查看慢请求。点详情查看所选账号和上游错误。请求开始后由网关更新执行阶段，显示「响应写出」表示网关已开始写响应，可能包含 SSE 心跳。首 Token 数据单独取自网关记录。
- **账号质量**优先显示连续失败和换出较多的账号。先看首次成功率、换出请求数和 429，再检查可调度状态、401/403、5xx 和首 Token P95。只展示窗口内有流量或仍在执行的账号。账号可用性来自官方运维接口。
- **渠道商**以一个分组为统计单位。点击分组可查看该组请求。今日扣费和 Tokens 来自原有仪表盘分组统计，按浏览器当地日期取数，包含原报表覆盖的所有业务。账号可用性和当日用量每分钟刷新，缺少结算记录显示横线。
- **告警中心**固定使用全站和各分组的近 5 分钟窗口，独立于页面筛选。可保存阈值、静默一小时、提前解除静默、检查历史通知结果。关闭自动刷新不会停止服务端评估。

## 指标口径与边界

上游账号 A 返回 429，网关换到 B 后成功，统计为 1 条结束请求、0 次首次成功、1 次重试后成功、1 条换号请求。A 计入换出和 429，B 计入成功完成。单个请求多次换号时，全站换号占比的分子仍只加 1。换号次数看请求详情。

- 仅采集网关已鉴权、具有分组的模型 HTTP POST，包括普通 JSON 和流式 SSE。覆盖 messages、responses、chat/completions、Gemini 模型调用、embeddings 和常用图片、视频推理入口。WebSocket 多轮会话、文件上传、轮询及未进入推理的异步任务提交不计入。
- 首次成功取最终 2xx、未换号且没有采集到上游错误的请求。账号首次成功率只计算首选该账号的请求。账号涉及请求数按请求和账号去重。上游 429、401/403 依赖网关写出的账号错误事件，5xx 也覆盖最终网关错误。计入网关已识别的 SSE 流内失败。同账号内部重试若未生成事件则无法识别。每条最多 12 条选择和错误记录。
- 视频理解按实际执行的网关请求计数。排队单独展示，队列已满的拒绝单独计数。视频处理以原「视频任务」页面的最终状态为准。监控中心不把 202、轮询 200 或结果存储成功当作模型推理成功。
- 请求仅在内存更新，后台每秒批量写 Redis。每个实例最多跟踪 2,048 条执行记录，写入缓冲上限 4,096 条，实例快照 12 秒过期。所有实例共享最近一小时最多 10,000 条已结束请求与排队拒绝记录，页面最多展示最近 100 条已结束请求。达到上限会提示，窗口可能不完整。Redis 写入失败或进程退出可能丢失样本。不能用监控样本对账。
- 监控模块不存储 Key 明文、请求正文、提示词、模型回答、原始错误文本或视频链接。保存数字 ID、受限格式的模型名、状态码、时序、任务 ID 和客户端请求 ID。管理接口继承原管理员鉴权、审计和合规检查。
- 系统设置中的运维监控与实时监控都需开启。实时开关最多约 30 秒同步。关闭后历史数据按原保留策略过期。监控规则使用 Redis 的 `custom:traffic:v1:rules`，默认持久保存，依赖现有 Redis 持久化。监控键只使用 `custom:traffic:v1:` 前缀，读取视频任务使用已有只读接口。

## 告警与飞书

本地默认仅站内记录，后台每 30 秒评估。多实例共用 Redis 评估租约，合并同轮变更，异常持续期间不重复通知。样本不足不发送恢复通知。持续 15 分钟没有有效观察的异常自动移除。保留最近 100 项事件，状态键停止更新后 7 天过期。数值阈值填 0 可关闭对应规则，最少请求数须大于 0。

| 范围 | 默认触发条件 |
| --- | --- |
| 全站或单组 | 至少 50 条结束请求，最终成功率低于 95%、上游 429 占比超过 10% 或换号占比超过 20% |
| 单账号 | 在窗口内连续失败至少 5 次 |
| 单组 | 账号清单中有绑定账号，连续至少 1 分钟可用账号为 0 |
| 视频 | 最长排队达到 120 秒，或 5 分钟内出现排队拒绝 |

### 绑定飞书群

1. 参照[飞书自定义机器人使用指南](https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot?lang=zh-CN)，在目标群添加自定义机器人。若设置安全关键词，可用 `Sub2API`。
2. 打开 **业务监控 → 告警中心 → 飞书群机器人**，粘贴 Webhook 地址。仅接受飞书官方 `https://open.feishu.cn/open-apis/bot/v2/hook/` 地址，启用签名校验时一并填入签名密钥。点 **保存机器人** 后立即生效，无需重启。保存不会发消息。
3. 如需试发，点 **发送测试消息** 并确认。即使通知关闭或静默，手动测试也会向已绑定的群发送一条消息，每 10 秒最多一次。
4. 准备好接收真实告警后，勾选 **发送到飞书** 并点 **保存规则**。只推送新触发和恢复的事件。更换机器人或解绑会关闭通知。更换时重新填写完整地址及签名密钥。

Webhook 和签名密钥在 Redis 的 `custom:traffic:v1:feishu` 内加密保存。接口不回显，审计记录省略绑定请求正文。绑定依赖所有实例一致且稳定的 JWT 密钥，变更后需重新绑定。Redis 数据丢失会失去绑定和规则。部署时也可用运行环境变量 `TRAFFIC_FEISHU_WEBHOOK` 和可选的 `TRAFFIC_FEISHU_SECRET` 预设机器人。有效的环境配置优先，页面不允许覆盖。请勿提交真实配置。

静默期间仅保留记录。消息只含指标、数值和分组或账号数字 ID，单条列出前 15 项变更。4 秒超时，飞书返回成功码才记为已发送，失败会在事件列表标明，不自动重发。Redis 或应用整体宕机时需依赖外部探测。

## 跟进官方版本时的检查点

主要实现独立保留在 `backend/internal/custom/monitor/` 和 `frontend/src/features/traffic-monitor/`。无需修改上游的数据库迁移、依赖清单、调度算法、CI 或部署文件。

| 接入文件 | 合并后核对 |
| --- | --- |
| `backend/internal/server/router.go` | 已创建 admin 组，在注册网关前调用一次 `monitor.Register` |
| `backend/internal/server/middleware/audit_log.go` | 保留飞书绑定接口的请求正文省略规则 |
| `backend/internal/handler/ops_error_logger.go` | 模型、账号选择、开始写响应、SSE 失败的四个观察点，以及上游事件和首 Token 字段 |
| `backend/internal/handler/openai_video_monitor.go`、`backend/internal/server/routes/video_tasks.go`、`backend/internal/pkg/videotask/monitor.go` | 定制视频模块中的任务 ID、队列拒绝及只读活动列表 |
| `frontend/src/router/index.ts`、`frontend/src/components/layout/AppSidebar.vue` 和中英文语言入口 | 管理员路由、菜单开关及翻译导入 |

在仓库根目录执行以下本地检查。测试使用临时 Redis 模拟实例和本地 HTTP 接收器，不用真实飞书、模型或生产密钥。前端沿用项目锁文件和已安装的依赖。

```bash
(cd backend && go test -count=1 -race -tags=unit ./internal/custom/monitor ./internal/pkg/videotask)
(cd backend && go test -count=1 -race -tags=unit -run 'CustomTraffic|Ops|Video|GatewayRoutes|CustomAdminKey' ./internal/handler ./internal/server/routes)
(cd backend && golangci-lint run ./internal/custom/monitor)
(cd frontend && node_modules/.bin/vitest run src/features/traffic-monitor src/views/admin/__tests__/VideoTasksView.spec.ts src/i18n/__tests__/localeKeyCompleteness.spec.ts src/components/layout/__tests__/AppSidebar)
(cd frontend && node_modules/.bin/vue-tsc -b)
```

`TestCustomTrafficAcceptance` 通过实际 Gin 中间件和管理接口模拟首个账号限流、换号、流式输出和请求结束。若官方新增网关路径或更换上下文结构，检查 `observe.go` 中的入口名单、账号选择和错误归属。

## 账号能力评测

入口在「业务监控 → 能力评测 → 单号检测」。也可以从「账号质量」点「单号检测」直接带入账号。只需一个待测账号。管理员确认本次调用次数后才会执行，后台不自动评测。使用可调度的 OpenAI OAuth 账号、`gpt-6.3-astra`、`high` 和流式 Responses，沿用账号测试的认证和代理。拒绝影子账号、过期令牌、模型改写和不可用代理。

- **快速筛查** 六个场景各一题，单账号最多调用 6 次。全部返回后，从首次启动起 30 分钟内，可对原卷追加 12 次补齐完整卷。
- **完整评测** 每个场景包含原题、关键条件变化和无关变化，共 18 题，单账号最多调用 18 次。每次新卷独立生成，后台不接受自定义题面或目标地址。
- **双号复核** 仅供需要时手动选择。两个不同上游身份使用同一套题，交替先后顺序，筛查、完整和补齐分别最多 12、36、24 次。复核页的对比分只看双方均完成且格式合规的题，个人趋势分别计分。
- **停止条件** 单次上游请求限时 120 秒，首次超时记缺失，不重试。第二次超时或者遇到其他上游、账号和配置异常就停止。单次启动限时 30 分钟。停止评测会取消在途请求，已发生的上游用量无法撤销。使用账号真实额度，不计入客户账单。
- **判分** 本轮答对率只统计本账号内容可判分的回答。格式错误、超时和其他缺失另列。延迟取首个输出正文片段，与流量面板首 Token 的口径存在差异。速度、推理 Token 和另一账号的成绩均不参与个人下降判定。
- **数据** Redis 前缀 `custom:quality:v1:`，原始答卷保留最近 14 天内的 30 条。全站同一时刻只允许一个任务，进程中断后不自动续跑。只持久化合成题的版本、随机种子、账号与代理编号、身份摘要、输出和指标。无数据库迁移，不读客户请求正文，不发飞书，不自动切换账号或触发健康恢复。
- **跟版** 主要代码在 `backend/internal/custom/quality` 和 `frontend/src/features/traffic-monitor/quality`。集成点为路由注册、两个名为 `custom_quality.go` 的账号测试适配文件，以及原面板和语言包入口。重点复核账号仓库读取、OAuth 出站配置、SSE 终态与用量字段、Ops 开关和管理员鉴权。修改生成规则、判分或请求协议时请递增题库版本，防止历史数据被按新规则重建。旧版历史可查摘要和原回答，题面只对当前版本重建。

### 账号趋势

单号答卷保存完成当时的判断和历史依据。「能力评测 → 账号趋势」按当前 14 天窗口重算，可展开查看超时题型、首段正文最慢的题型、答错场景和各轮结论。点击「换卷复测」只带入账号和模式，确认调用次数后才会执行。

| 结论 | 统计口径 |
| --- | --- |
| 本轮表现正常或偏低 | 没有 3 轮历史前，只评价本轮。筛查错至少 2 题或完整卷错至少 3 题提示偏低。长期低分但没有继续下降时也会提示本轮偏低。 |
| 证据不足 | 本账号存在缺失、格式错误或重复卷，本轮不参与变化判定和基线计算。 |
| 未见明显下降 | 已有 3 轮有效历史，成绩接近基线或更好且本轮未触及低分阈值。 |
| 较历史下降，建议复测 | 较个人基线少答对至少 2 题（筛查）或 3 题（完整卷）。下降期间暂停更新基线，防止持续低分稀释历史差距。 |
| 疑似降智 | 至少两轮连续有效新卷均达到下降阈值，每轮至少两个场景出现错误，首尾启动时间相隔至少 1 小时。表现恢复后重新计数。 |

个人基线取此前最近 3 至 5 轮纳入基线的答对题数中位数。须同账号、上游身份、代理 ID、题库版本、模型、档位和模式。双号复核的历史也可用于各自的基线，对方失分或单题超时不会排除本账号的完整答卷。

`POST /api/v1/admin/traffic-monitor/quality` 中省略 `control` 即为单号。参数 `candidate`、`mode` 和 `confirm_calls` 必填，补齐还需传 `prior`。服务端校验调用预算，拒绝账号、身份、代理或模式不符合原卷的补齐请求。只读查询中单号摘要标有 `single: true`，完成后 `selected.assessment` 提供判定结果。兼容旧双号数据结构，单号保留空的第二槽，不向它发起请求。

这些阈值供人工筛查，尚未用长期样本标定。不会触发付费请求、告警或账号状态变更。耗时只作排查参考。代理 ID 不保证物理出口不变。

只读接口 `GET /api/v1/admin/traffic-monitor/quality/trends?mode=screen` 支持 `screen` 与 `full`。每个版本和请求配置的每种模式保留 14 天内最近 300 轮完成摘要，每个账号展示最近 10 轮。摘要与任务完成状态在同一次 Redis 事务写入，不包括题面和答案。补齐同一张卷时保留筛查摘要，完整卷另计。没有历史摘要时从新完成的评测开始积累。停止或中断的任务仅留在评测历史。

在仓库根目录运行以下检查。测试均使用模拟上游。

```bash
(cd backend && go test -race -count=1 ./internal/custom/quality/... ./internal/custom/monitor)
(cd backend && go test -tags unit -count=1 ./internal/handler ./internal/service -run '^(TestCustomTrafficAcceptance|TestQualityPinnedTransport)$')
(cd backend && golangci-lint run ./internal/custom/quality/...)
(cd frontend && node_modules/.bin/vitest run src/features/traffic-monitor src/i18n/__tests__/localeKeyCompleteness.spec.ts)
```
