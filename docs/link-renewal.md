# LINK 房间接口续期对照

VPS 报告称两个来源在过期后均返回 HTTP 200 和 `{}`。本轮没有连接 VPS，也没有取得真机或模拟器的授权会话。下表来自本地 Go 模拟传输，按来源独立运行。请求名表示用途，不推断真实路径。所有字段只展示结构。

| 来源 | 情形 | 请求顺序、HTTP 状态与响应结构 | 结果 |
| --- | --- | --- | --- |
| ME LINK | 有效 | GET 房间 → 200 `{"data":{"talkRooms":[{"id":…}]}}` | 返回列表 |
| ME LINK | 过期 | GET 房间 → 200 `{}` | 旧版报缺列表。新版另查请求所用 JWT 的 exp |
| ME LINK | 正常空列表 | GET 房间 → 200 `{"data":{"talkRooms":[]}}` | 返回 0 条，停止 |
| ME LINK | 续期后重查 | 上述空对象且已到期 → POST 续期 → 200 `{"data":{"accessToken":…,"refreshToken":…}}` → 保存 → GET 同页 → 200 `{"data":{"talkRooms":[{"id":…}]}}` | 返回列表 |
| JOY LINK | 有效 | GET 房间 → 200 `{"data":{"talkRooms":[{"id":…}]}}` | 返回列表 |
| JOY LINK | 过期 | GET 房间 → 200 `{}` | 旧版报缺列表。新版另查请求所用 JWT 的 exp |
| JOY LINK | 正常空列表 | GET 房间 → 200 `{"data":{"talkRooms":[]}}` | 返回 0 条，停止 |
| JOY LINK | 续期后重查 | 上述空对象且已到期 → POST 续期 → 200 `{"data":{"accessToken":…,"refreshToken":…}}` → 保存 → GET 同页 → 200 `{"data":{"talkRooms":[{"id":…}]}}` | 返回列表 |

## 边界与复验

- 只有房间 GET 的 200 空对象、可用续期凭据和本地已到期的 JWT 时间同时满足才新增续期。完整空数组即使遇到已到期时间也不续期。保留原有 401 恢复入口。续期明确返回 401 且已配置密码时保留原有密码登录。原始 401 且没有续期凭据时仍兼容已有密码登录配置。
- 房间请求或续期收到 403、429、超时，或保存失败即停止。续期成功只重查一次。每个账号客户端按请求发出时的凭据共享同一次续期结果。
- 在 apps/gotobot 运行 `go test -mod=readonly ./internal/collector/melink ./internal/collector/joylink -count=1`，再加 `-race` 复验。TestLINKRenewal 覆盖两个来源，TestLINKConcurrentRenewal 在共享客户端上验证 8 个并发 401 遇到续期成功或限流均仅发一次续期。

## 未核验项 / 局限

没有实测两端是否签发带整数秒 exp 的 JWT。仅解析本地令牌时间用于判断到期，不做签名验证或授权判断。令牌不透明、缺少有效时间或本机时钟不准时，不能据此确认线上恢复。未验证不同进程或不同客户端实例之间的协调。
