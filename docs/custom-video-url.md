# custom 分支 · 视频 URL 与镜像发布

基于官方 v0.2.33，保留原有 `POST /v1/files`、`file_id` 和删除接口。在 OpenAI 分组的非流式 `POST /v1/responses` 中，用户也可以提供一个 HTTPS MP4 链接。这个字段是本项目的扩展。原有 OAuth 抽帧和 API Key 上游中继共用一份下载结果。

## 开启前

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

## 测试与手动构建

在仓库根目录执行。路由测试使用模拟下载源和上游，不需要生产凭证。

```bash
(cd backend && go test -race -count=1 -tags=unit ./internal/pkg/openaivideo)
(cd backend && go test -count=1 -tags=unit -run 'VideoRead|VideoURL|TestCustomImage' ./internal/config ./internal/service ./internal/server/routes)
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
