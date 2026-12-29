# TOS 整片转发函数

适用于已有视频权限的直连 OpenAI OAuth 分组。调用端配置与请求格式见 [视频 URL](../../docs/custom-video-url.md)。函数用短时签名链接访问单个源对象和单个上传目标，无需桶 IAM 角色、OAuth 令牌或长期存储密钥。

## 部署

1. 在仓库外的私有目录创建 `relay.json`。目录权限 0700，文件 0600 或 0640，仅应用账户及可信运维可读。使用安全随机源生成 32 字节密钥再进行标准 Base64 编码。下方值均为占位符。公网与同地域内网主机分别列出，禁止通配符。使用服务端签发的短时 HTTPS GET URL，内网域名要在签发前选定。
2. 创建按需伸缩的 Python 3.12 Linux x86_64 事件函数，入口 `index.handler`。起步配置为 512 MiB、单实例并发 1、最多 4 个实例、最小 0、超时 240 秒。需要允许出网 HTTPS，测试阶段优先选择与私有桶同地域的函数。
3. 配置 API 网关 POST 路由到该函数，超时 230 秒，使用 HTTPS 域名。推荐每个网关副本每秒 4 个请求并限制访问来源。生产使用自有域名和可信证书，避免依赖测试域名。不记录请求正文、签名 URL 或响应内容。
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
  python3 -m pip install --target package --platform manylinux2014_x86_64 \
    --python-version 3.12 --implementation cp --abi cp312 --only-binary=:all: \
    -r "$worker/requirements.txt"
  python3 "$worker/package.py" "$config" "<probe_host>"
)
```

## 验证

在仓库根目录使用安装了 `requirements.txt` 依赖的本机 Python 运行离线单测。使用 Go 命令检查已发布的真实网关与函数。检查会产生少量网关、函数和网络用量，不使用 OpenAI 账号或模型。

```sh
python3 -m unittest discover -s deploy/vefaas
cd backend
export GATEWAY_CODEX_VIDEO_RELAY_CONFIG="$HOME/.config/sub2api-video/relay.json"
go run ./cmd/video-relay-check -count 3 -interval 20s
# 可选。文件仅含一条签名 GET URL，使用 0600 权限，测完删除。
go run ./cmd/video-relay-check -source-file /private/path/source.txt
```

默认检查会经过网关和函数，在函数侧对指定上传主机做 TLS 验证并向根路径发 HEAD。根路径没有文件签名，400、403 或 404 只能证明收到 HTTP 响应。408、429、5xx、TLS 或网络失败会报告错误。只要有一次检查失败，命令以非零退出。可将单次检查接入外部监控并设置连续失败告警。可选的 `-source-file` 只验证 TOS 预检，完整写入与问答需要另行使用真实签名上传和模型。

## 边界和故障处理

- 控制报文由 AES-256-GCM 加密认证。请求有效期 60 秒，回复绑定请求随机数。单实例内拒绝重复事件，跨实例使用条件写入保护已写对象。超时后的写入结果可能未知，不会自动换账号重放。
- 预检限 12 次 Range GET、8 MiB 元数据，检查 MP4 容器和视频轨。上传锁定 ETag 与长度，校验返回回执中的长度、ETag 和 SHA-256 格式。源对象未提供可信内容摘要时，回执摘要仅表示函数发送的字节，不能证明目标内容逐字节一致。
- 仅允许 HTTPS 标准桶域名、约定的上传域名和受限上传头，不跟随重定向。短暂网络错误最多尝试 3 次，证书错误、对象变更、无权限等直接停止。重复整片请求可能增加出网费用。
- 上传阶段客户端超时 220 秒。客户端到 Sub2API 的超时还需覆盖排队、上传、视频读取、模型推理。检查实际分配的上传节点、响应码和耗时，单个探测域名不代表全部节点。
- 函数侧以 256 KiB 分块传输完整 MP4，不落盘。网关只接收控制报文。函数并发上限低于 Sub2API 的全局 URL 并发上限时，突发请求可能被拒绝。默认不创建常驻探测任务。
