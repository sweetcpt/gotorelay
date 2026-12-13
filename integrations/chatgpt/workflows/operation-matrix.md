# 本地操作能力矩阵（24 个动作 / 6 个 MCP 操作工具）

默认 42 只读工具完全不变。操作模式是明确 opt-in，按真实服务端 grant 注册能力，以下仅在对应业务 owner、精确对象/相关对象 allowlist、scope 和独立凭据都有效时才可用。所有动作通过实际 preview → prepare → 可信批准（或窄 direct 策略）→ execute → get_operation / 旧读工具复核；不是通用 HTTP。每项下述实现由 TestRealActionE2E 的 stdio、Streamable HTTP 两条路径实测，外部边界为离线注入，不是真实对外发送。

| Action | Scope | 实际 owner / 受控输入与效果 | 策略 |
|---|---|---|---|
| submit_media | write:tasks | api/mcp_media.go + TaskQueue/Ledger/Worker；精确 X/Instagram/YouTube/Bilibili/TikTok HTTPS 媒体 URL（仅运行时能力列表的平台）、已配置 Telegram 目标别名；真实持久受理和自动交付，非纯下载 | 批准 |
| retry_task | write:tasks | tasks/ledger.go PrepareRetryIf；现有失败任务，保留媒体、失败兄弟目标，冻结成功和 uncertain | 批准 |
| cancel_task | write:tasks | worker/cancel.go + Ledger CancelIf；可取消任务，拒绝 in-flight/uncertain | 批准 |
| run_collector | write:monitor | collectors/runtime.go RunOneBySourceGuarded；明确 Go owner 或签名同进程 Python owner 的已有来源；IG Python 需 related=stories/feed_reels；实际来源锁/冷却/去重和冻结目标 | 批准 |
| create_person | write:monitor | SourcesTargetsStore；new:person + name | 批准 |
| rename_person | write:monitor | SourcesTargetsStore；per_ + name，仅显示名 | 可窄 direct |
| bind_source | write:monitor | Person/SourceRegistry；per_ + related src_，去重 CAS | 批准 |
| create_source | write:monitor | SourceRegistry；new:source，规范 X/IG 公开身份，默认禁用；不自动启动 | 批准 |
| set_source_enabled | write:monitor | SourceRegistry CAS；src_ + enabled，已挂接 owner 动态 gate，未知 owner 不声称生效 | 批准 |
| recover_instagram_pool | write:monitor | 精确授权 instagram_shared。要求上一个和下一个 generation、孤儿进程核验及独立批准，已配置的 generation 必须与请求一致。| 批准 |
| set_monitor_config | write:monitor | 已有 X/IG/YT SourcesStore；number=fetch limit，number2=cooldown minutes，仅保存/回读 | 批准 |
| add_recorder_room | write:recording | ShowroomBilibiliStore；new:showroom_room + public_id，保存并读回，需另行安全重启 | 批准 |
| update_streamlink_target | write:recording | StreamlinkTargetStore；slt_ + name / number=retry seconds / number2=retry attempts；不改变 URL 或启停 | 批准 |
| set_streamlink_settings | write:recording | StreamlinkTargetStore；streamlink + number=poll seconds、number2=max concurrent；只保存 | 批准 |
| probe_showroom | write:probe | 已配置 room_；固定 SHOWROOM HTTPS 单次实时状态请求，不启动录制；DNS/redirect 安全门禁 | 可窄 direct |
| probe_streamlink | write:probe | 已配置 slt_，仅规范 SHOWROOM 房间 URL；证据仅 provider live 状态，不代表 Streamlink 可播放 | 可窄 direct |
| verify_account | write:probe | 已配置 Bilibili Y2A 账号；现有受控 bridge check，验证/冷却、不回显 cookie | 可窄 direct |
| set_upload_priority | write:config | 实际全局 TransferPriorities 文件；upload_priority + values，读回顺序，非单任务优先级 | 批准 |
| create_route | write:config | Manager；new:route + name/platform/number(priority)/targets/required/enabled；严格站点，旧冻结任务不变 | 批准 |
| update_route | write:config | Manager；route_，只改允许的 name/priority/targets/required/enabled | 批准 |
| set_delivery_rule | write:config | AccountStore；已配置 src_ 新增/编辑、已有 acct_ 编辑，platform + values=[telegram/bilibili/acfun] + enabled/targets/related；只修改一个通道 | 批准 |
| set_notification_rule | write:config | AccountStore；new:notification_rule 或 notify_，name/values/targets/enabled，已验证目标 | 批准 |
| set_target_enabled | write:config | AccountStore TelegramTarget；tgt_ + enabled，不改目标 ID | 批准 |
| set_account_enabled | write:config | AccountStore；acct_ + enabled，不改凭据 | 批准 |
| set_integration_enabled | write:config | AccountStore 单 owner policy；支持的固定平台 + enabled，外部 recorder 开关不变 | 批准 |

## 明确边界和证据缺口

- 媒体安全范围：TikTok 保留原受限直连执行器；Linux 明确 opt-in 并通过实际 Bubblewrap、固定版本 gallery-dl/yt-dlp probe 后，支持 X 单帖图片/视频、IG 单个 Post/Reel/Story（登录仅已有 session/pool）、YouTube/Bilibili 单视频 progressive HTTPS MP4。无可用单文件格式即失败，不走 DASH/HLS、合并、通用 CLI 或旧非隔离执行器 fallback。网络命名空间隔离、Unix CONNECT broker 只准平台域名、全部 DNS 答案公网校验并固定实际拨号、禁止 HTTP/任意端口、64 MiB/32文件/超时边界。Windows 不声称具有 Linux kernel 隔离能力。真实平台和账号未实测。
- 立即采集只支持可证明归属的 Go owner 或现有 Python 调度进程（X timeline、IG stories/feed_reels、YT Live）。Python 依赖签名心跳/配置修订、原子 claim、owner 与 stream 精确匹配、签名 forward 和冻结 route 实时复核。拒绝外部 owner、冲突、过期、冷却/暂停和重复执行；超时需按 operation 回查，不能盲重试。操作完成仅代表采集调用，不代表下游投递成功。
- Streamlink 任意 URL 无可信有界探测器，拒绝；SHOWROOM 状态不代表实际录制/播放。Y2A 现有远程验证只支持可证明的已配置 Bilibili 账号；不外推为其他账号的健康。
- 禁止任意目标 ID/配置覆盖、凭据读取/导入/切换、强制清理/删除、replay/reset、停止录制/重启服务/任意命令。配置保存与运行时生效严格区分；未知结果 uncertain，不盲重发。新来源不自动增加 allowlist，需 owner 独立配置。
- 审批/执行 API 只接收 loopback、独立 token、精确 action/owner/identity/node/object/related/policy，拒绝浏览器 Origin/Cookie。Owner token 与 adapter/旧 API/只读 token 不同，不向 MCP 暴露批准工具。审批绑定 HMAC digest/nonce/revision/冻结目标/过期，原子持久认领后执行；单进程持锁、崩溃 uncertain，不承诺外部 exactly-once。
- 真实远程 Host、OAuth/TLS、生产发布、实际账号连接/平台下载/投递与外部 recorder reload 未验证；正式上线另行授权。

机器契约：action-contract.json，action-tools-list.json（真实测试身份的 48 项 tools/list 快照，非生产 allowlist），apps/mcp/spec/gotobot-actions.yaml。运行 integrations/chatgpt/tests/acceptance.py 复跑全部测试。
