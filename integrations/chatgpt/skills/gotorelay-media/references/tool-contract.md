# gotorelay-media evidence

1. 用 list_tasks 按状态、来源、目标、安全搜索词和时间范围筛选，按 next_cursor 分页。
2. 用 get_task 查询任务详情与真实磁盘证据；get_delivery_receipts 和 get_media_info 分别读取目标回执与媒体元数据。
3. 不把终态等同于交付成功；uncertain 需对账，不重发。保留状态不是磁盘存在证据。

See ../../workflows/contracts.json and tools-list.json for the verified contract. All operations are read-only; unknown is not success.
