# TOS 整片转发函数

适用于已有视频权限的直连 OpenAI OAuth 分组。调用端配置与请求格式见 [视频 URL](../../docs/custom-video-url.md)。原有短时签名链接无需函数角色。无签名来源可使用 veFaaS 的 IAM 角色。两种方式均不向函数提供 OAuth 令牌或长期存储密钥。

## 部署

1. 在仓库外的私有目录创建 `relay.json`。目录权限 0700，文件 0600 或 0640，仅应用账户及可信运维可读。使用安全随机源生成 32 字节密钥再进行标准 Base64 编码。下方值均为占位符。公网与同地域内网主机分别列出，禁止通配符。使用服务端签发的短时 HTTPS GET URL，内网域名要在签发前选定。
2. 创建按需伸缩的 Python 3.12 Linux x86_64 事件函数，入口 `index.handler`。起步配置为 512 MiB、单实例并发 1、最多 4 个实例、最小 0、超时 240 秒。需要允许出网 HTTPS，测试阶段优先选择与私有桶同地域的函数。
3. 配置 API 网关 POST 路由到该函数，超时 230 秒，使用 HTTPS 域名。推荐每个网关副本每秒 4 个请求并限制访问来源。测试可沿用火山默认域名。不要记录请求正文、签名 URL 或响应内容。
4. 在仓库根目录执行下方打包命令，把 `probe_host` 参数换成实际上传地址的主机名，不含路径和签名。用专用的私有目录上传 `relay.zip` 至函数，并发布版本。ZIP 内含函数侧密钥，限制函数代码读取和下载权限，不作为 CI 制品发布，部署后移除本地 ZIP。
5. 把同一份 `relay.json` 只读挂载给 Sub2API，设置 URL 开关、分组 ID 和配置文件路径。新增桶或轮换密钥时需同步更新函数包和应用配置。建议新旧版本分开验证，切换成功后撤销旧入口。

```json
{
  "endpoint": "https://relay.example.com/v1/video/transfer",
  "hosts": ["example-bucket.tos-cn-beijing.ivolces.com", "example-bucket.tos-cn-beijing.volces.com"],
  "key": "<base64-encoded-random-32-bytes>"
}
```

```sh
worker="$PWD/deploy/vefaas"
config="$HOME/.config/sub2api-video/relay.json"
work="$(mktemp -d)"
(
  cd "$work" || exit 1
  # 在 Linux x86_64 Python 3.12 环境安装，避免带入宿主机的本地扩展。
  docker run --rm --platform linux/amd64 -v "$work:/work" -w /work \
    -v "$worker/requirements.txt:/requirements.txt:ro" python:3.12 \
    python -m pip install --no-cache-dir --target package -r /requirements.txt
  python3 "$worker/package.py" "$config" "<probe_host>"
)
```

## 可选的私有对象读取

按[火山函数角色说明](https://docs.volcengine.com/docs/vefaas/granting-insts-the-permissions-for-accessing-cloud-services-through-iam-roles?lang=zh)创建仅信任函数服务的角色。固定桶模式仅需 `tos:GetObject`。无需列举对象、写入、删除或修改 ACL。优先按桶名与前缀收窄[对象资源范围](https://docs.volcengine.com/docs/torch-object-storage/configuring-iam-policies?lang=zh)，如 `trn:tos:::example-bucket/clips/*.mp4`。绑定函数后发布。限制可修改该函数、读取代码包和将该角色分派给其他函数的运维人员。

在私有配置中保留原字段，另外增加以下字段。为 `iam_key` 单独生成 32 字节密码学随机值并使用标准 Base64 编码。原来的中转密钥不能授予 IAM 权限。请勿提交真实配置。

```json
{
  "iam_key": "<independent-base64-encoded-random-32-bytes>",
  "iam_rules": [
    {"group_id": 42, "bucket": "example-bucket", "prefix": "clips/"},
    {"group_id": 43, "bucket": "example-bucket", "object": "qa/demo.mp4", "verify_only": true}
  ]
}
```

分组 ID 仅为示例。空数组拒绝全部无签名请求。每条规则必须有正整数 `group_id`，并在固定桶名 `bucket` 和自有桶账号 `owner_id` 之间二选一。可选 `prefix` 应以斜杠结尾，或指定单个 `object`，均用未编码的对象键，不加前导斜杠。两项都省略会允许范围内全部匹配的 MP4。可选 `until` 为截止时间的 Unix 秒数。仅验证读取时设置 `verify_only: true` 并添加截止时间。任意一条有效规则允许即可，请避免重叠授权。

### 自动识别本账号的桶

例如 `{"group_id": 42, "owner_id": "12345678"}`，替换为专属分组和本账号的数字 ID 字符串。给函数角色增加只读的 [tos:ListBuckets](https://docs.volcengine.com/docs/torch-object-storage/list-buckets?lang=zh)，GetObject 仍需限定到授权的 MP4。不要授予 ListObjects。该模式会覆盖未来新建的桶，仅向可信内部分组开放。

应用端限制分组、标准 TOS HTTPS 主机和 MP4 路径。北京函数在预检和实际读取前分别通过固定的北京内网端点核对账号、桶名、地域及返回的端点。验证失败即拒绝，桶清单不会返回客户端。北京桶优先走内网，其他地域使用对应公网端点，可能产生跨地域流量。新桶在清单中可见且允许角色读取后即可使用无签名 URL，无需为每个桶修改配置。带签名 URL 始终要求 `hosts` 精确匹配，不能使用自有桶规则兜底。

调整固定桶、签名来源、授权范围或轮换密钥时，使用同一份配置重新打包发布函数，并同步到 Sub2API 后重启。还需在应用的 URL 分组名单中配置允许的 ID。跨地域使用对应的公网桶主机，避免加入不可达的内网域名。固定桶无签名模式优先选择已列入名单的同桶内网主机，使用事件上下文的临时凭证在函数内签发 5 分钟 GET 链接。用户提供的签名链接按原地址读取，不会改写域名或追加角色权限。

## 公网 HTTPS 整片中转

如需让现有和未来 OpenAI 分组自动使用公网直链、已放行主机的签名链接和异步任务，先部署新版函数，再仅在应用的私有 JSON 设置 `"public_all_openai_groups": true`。保留原 `public_group_ids` 兼容旧客户端。带有 `public_platform` 的公网任务必须经网关认证、加密并绑定真实正整数分组 ID，不能与 IAM 一起使用。签名和 IAM 路径不发送平台声明。不要扩大 `iam_rules` 或显式分组名单。参见[分组规则](../../docs/custom-video-url.md#自动开放给-openai-分组)。

如需让指定组使用普通公网视频，在应用和函数的私有配置中加入 `"public_group_ids": [42]`。换成实际允许的分组 ID，同时在网关配置相同的 URL 分组。空数组或不配置会保留原来的行为。不要把普通视频主机加入 TOS 的 `hosts`，也不需要给函数增加 IAM 权限。

每一跳检查目标、解析得到的所有地址和连接对端，固定公网地址连接并按原域名验证 TLS。仅 GET，最多三次跳转，不带 Cookie、Referer、上传头或角色凭据。标准 TOS 域名不能作为普通入口或跳转目标。

支持带查询参数、没有扩展名或自定义 HTTPS 端口的文件直链。支持分段读取和强 ETag 的源站可按范围预检。其他源站可能需要两次整片 GET，以 SHA-256 绑定预检和上传。上传前在函数匿名临时文件内验证大小和视频轨，关闭后自动释放。函数不设置固定的单视频字节数上限。每个普通公网并发需要约一份完整 MP4 的临时空间，函数会根据文件系统实时可用空间留出 32 MiB 运行余量，磁盘不足时停止并报告 `storage_exhausted`。已配置的 TOS 来源按块转发，不需要整片临时盘。继续限制可信分组、并发、时间和预检元数据预算，关注出网及函数调用成本。超大文件仍受上传服务和函数运行时间约束。

更新应用与函数两端后才能移除旧版本的大小限制。可在本目录运行以下离线测试。大文件用例实际读写 600 MiB 以上模拟数据，不访问真实源站或模型。

```sh
SUB2_TEST_LARGE_RELAY=1 uv run --python 3.12 --with-requirements requirements.txt python -B -m unittest discover
```

## 验证

在仓库根目录使用安装了 `requirements.txt` 依赖的本机 Python 运行离线单测。使用 Go 命令检查已发布的真实网关与函数。检查会产生少量网关、函数和网络用量，不使用 OpenAI 账号或模型。

```sh
python3 -m unittest discover -s deploy/vefaas
cd backend
export GATEWAY_CODEX_VIDEO_RELAY_CONFIG="$HOME/.config/sub2api-video/relay.json"
go run ./cmd/video-relay-check -count 3 -interval 20s
# 文件仅含一条签名 GET URL，使用 0600 权限，测完删除。
go run ./cmd/video-relay-check -source-file /private/path/source.txt
# 仅访问 TOS。文件只含无签名 URL，43 为单文件验收组示例。
go run ./cmd/video-relay-check -source-file /private/path/unsigned.txt -group-id 43 -read-all
```

默认检查会经过网关和函数，在函数侧对指定上传主机做 TLS 验证并向根路径发 HEAD。根路径没有文件签名，400、403 或 404 只能证明收到 HTTP 响应。408、429、5xx、TLS 或网络失败会报告错误。只要有一次检查失败，命令以非零退出。若禁止接触 OpenAI，务必使用 `-source-file`。它只验证 TOS，附加 `-read-all` 时会按 ETag 完整读取并校验字节数，函数中逐块丢弃原片，不指定上传目标、不返回内容。完整上传和问答需要单独验证。

普通公网 MP4 也可用带 `-group-id` 的命令验证，`-read-all` 检查函数内完整读取，不会触发模型推理。

## 边界和故障处理

- 控制报文由 AES-256-GCM 加密认证。请求有效期 60 秒，回复绑定请求随机数。单实例内拒绝重复事件，跨实例使用条件写入保护已写对象。超时后的写入结果可能未知，不会自动换账号重放。
- 预检限 12 次 Range GET、8 MiB 元数据，检查 MP4 容器和视频轨。上传锁定 ETag 与长度，校验返回回执中的长度、ETag 和 SHA-256 格式。源对象未提供可信内容摘要时，回执摘要仅表示函数发送的字节，不能证明目标内容逐字节一致。
- TOS 分支和上游 PUT 只接受指定域名，不跟随重定向。短暂网络错误最多尝试 3 次，证书错误、对象变更、无权限等直接停止。重复整片请求可能增加出网费用。
- 上传阶段客户端超时 220 秒。客户端到 Sub2API 的超时还需覆盖排队、上传、视频读取、模型推理。检查实际分配的上传节点、响应码和耗时，单个探测域名不代表全部节点。
- TOS 分支以 256 KiB 分块传输完整 MP4，不落盘。网关只接收控制报文。函数并发上限低于 Sub2API 的全局 URL 并发上限时，突发请求可能被拒绝。默认不创建常驻探测任务。
