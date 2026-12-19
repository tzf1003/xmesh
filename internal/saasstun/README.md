# 独立部署 XMesh STUN

适用于 `xmesh-server --help` 同时列出 `--stun-only` 和 `--stun-listen` 的版本。STUN 用于发现客户端的公网 UDP 映射，设备授权和中继由 SaaS 平台处理。

1. 将专用域名（例如 `stun.example.com`）的 A 记录指向服务器公网 IPv4 地址。在安全组和主机防火墙放行 UDP 3478，使用能保留客户端源地址和端口的网络路径。多网卡主机建议绑定具体的本机地址。
2. 以普通用户运行以下命令，可将同一命令交给进程管理器托管。

   ```sh
   xmesh-server --stun-only --stun-listen 0.0.0.0:3478
   ```

3. 从外部网络发送 STUN Binding 请求，确认成功响应的事务 ID 与请求相同，且 `XOR-MAPPED-ADDRESS` 为客户端的公网映射。在 `xmesh-saas connect` 或 `xmesh-saas connector enable` 中指定 `--stun stun.example.com:3478`，将示例域名替换为实际域名。
4. 如需 IPv6，绑定可达的 IPv6 地址（例如 `[::]:3478`），验证 UDP 双向可达后再发布 AAAA 记录。停止服务时发送 `SIGTERM`，或在前台按 `Ctrl+C`。

每个监听器仅接受最长 512 字节的 Binding 请求，可携带 `SOFTWARE` 和末尾的有效 `FINGERPRINT`。每次只向请求来源回复一个数据报，最长 52 字节，最多比请求增加 24 字节。

每个 IPv4 地址或 IPv6 `/64` 每秒允许 8 次，突发上限 16 次。监听器总计每秒允许 512 次，突发上限 1024 次。来源表最多保留 4096 项，定期回收闲置 30 秒的记录。超限或格式错误的请求会被静默丢弃。公网部署建议在上游同时设置 UDP 流量限制。
