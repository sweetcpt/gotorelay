# gotorelay-recording evidence

1. get_showroom_overview、list_showroom_rooms、list_recorder_rooms、list_showroom_history 查询配置与观测记录；录制状态不是实时开播证据。
2. get_showroom_delivery_status 查询逐渠道阶段和分片计数；list_tasks(kind=recording)、get_task、get_delivery_receipts 关联账本。
3. get_streamlink_overview、get_streamlink_status、get_showroom_integration、list_recording_upload_accounts、get_recording_upload_config 查询实际配置/运行信息；get_qqlink_status 是独立 QQ 链路，不能当作统一回执。

See ../../workflows/contracts.json and tools-list.json for the verified contract. All operations are read-only; unknown is not success.
