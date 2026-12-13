# 下载和上传优先级

两套规则保存在同一份 JSON 文件，例如 `transfer-priorities.json`。

```json
{
  "download": [
    {"site": "youtube", "priority": 2},
    {"site": "showroom", "priority": 3},
    {"person_id": "person-example", "priority": 5},
    {"site": "showroom", "account": "room-example", "person_id": "person-example", "priority": 8}
  ],
  "upload": ["bilibili", "acfun", "telegram", "openlist"]
}
```

`download` 用来源平台、账号和人物 ID 匹配任务。每条规则填写需要同时满足的条件。条件更多的匹配规则优先，条件数相同取较高分。分值为 0–9，越高越先执行，未匹配为 0。同分沿用所在队列的原有顺序。使用人物设置里的 ID 及来源绑定里的账号或房间 ID。只有平台信息的链接可以命中平台级规则。

`upload` 从前到后排列上传渠道，可选 `bilibili`、`acfun`、`telegram`、`openlist`、`google_drive`。参与排序的目标由现有交付规则选定。同一任务中已就绪的目标按此列表排序，未列出的排在后面。新建 Go 任务的默认 Telegram 前置条件可由显式排列在前的 B 站或 A 站覆盖。已保存的任务仍遵守原来的目标依赖。SHOWROOM 网盘协调器继续等待自身投稿所需的结果。

Go 任务队列、SHOWROOM 投稿队列和 SHOWROOM 网盘扫描各自使用同一份规则挑选下一项可执行的工作。已经开始的录制、下载和上传继续运行。等待重试、文件未写完、或等待前置结果的项目在实际就绪后参与排序。录播和已有本地文件也可按来源优先级选择。

## 配置入口

在 Go 的 `config.yaml` 中填写规则文件的绝对路径。

```yaml
transfer_priority_file: /opt/tg-bot-go/transfer-priorities.json
```

在 SHOWROOM 的 `config.json` 中填同一路径。使用人物规则时，把 `priority_people_file` 指向已有的 idol-monitor 人物配置，并在 SHOWROOM 的 Python 环境中安装 `PyYAML`。

```json
{
  "transfer_priority_file": "/opt/tg-bot-go/transfer-priorities.json",
  "priority_people_file": "/opt/idol-monitor/config.yaml"
}
```

将这两个字段合入已有配置。Go 和投稿队列在启动时读取规则，SHOWROOM 网盘协调器每轮读取。配置为空时采用原有顺序。
