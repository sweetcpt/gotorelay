package gotobotclient

// Synthetic fixtures for the frozen machine API. All values are fabricated;
// no production data, credential, path, or account id is present. These same
// JSON shapes are exported to integrations/chatgpt via apps/mcp/testdata/
// fixtures (see INTEGRATION-CONTRACT.md).

const fixtureTaskID = "task-001"

const fixtureHealthEnvelope = `{
  "api_version":"mcp-v1",
  "data":{"ok":true},
  "observed_at":"2026-11-24T00:00:00Z",
  "freshness":"current"
}`

const fixtureHealthUnknownEnvelope = `{
  "api_version":"mcp-v1",
  "data":{},
  "observed_at":"2026-11-24T00:00:00Z",
  "freshness":"unknown"
}`

const fixtureTaskEnvelope = `{
  "api_version":"mcp-v1",
  "data":{
    "task_id":"task-001","status":"succeeded","terminal":true,
    "required_deliveries_complete":true,"retryable":false,
    "failed_deliveries":0,"uncertain_deliveries":1,"pending_deliveries":0,
    "updated_at":"2026-11-24T00:00:00Z","kind":"get","queue_state":"done",
    "source_display":"demo-source","media_summary":"retained",
    "deliveries":{"total":2,"done":1,"uncertain":1}
  },
  "observed_at":"2026-11-24T00:00:00Z",
  "freshness":"current"
}`

const fixtureTaskListEnvelope = `{
  "api_version":"mcp-v1",
  "data":{
    "items":[
      {"task_id":"task-001","status":"succeeded","updated_at":"2026-11-24T00:00:00Z","deliveries":{"total":1,"done":1}},
      {"task_id":"task-002","status":"failed","updated_at":"2026-11-23T00:00:00Z","deliveries":{"total":1,"failed":1}}
    ],
    "next_cursor":"opaque-cursor-2","limit":20,"total":2
  },
  "observed_at":"2026-11-24T00:00:00Z",
  "freshness":"current"
}`

const fixtureReceiptsEnvelope = `{
  "api_version":"mcp-v1",
  "data":{
    "items":[
      {"target_alias":"tgt_a1b2c3","platform":"telegram","required":true,"status":"done","attempts":1,"status_evidence":"receipt","has_receipt_id":true,"updated_at":"2026-11-24T00:00:00Z"},
      {"target_alias":"tgt_d4e5f6","platform":"bilibili","required":true,"status":"uncertain","attempts":1,"status_evidence":"frozen_uncertain","has_receipt_id":false}
    ],
    "next_cursor":"","limit":20
  },
  "observed_at":"2026-11-24T00:00:00Z",
  "freshness":"current"
}`

const fixtureMediaEnvelope = `{
  "api_version":"mcp-v1",
  "data":{
    "items":[
      {"artifact_id":"art_abc123","state":"ready","size_bytes":1048576,"media":{"container":"mp4","video_codec":"h264","audio_codec":"aac","duration_seconds":120.5,"width":1920,"height":1080},"retain_until":"2026-12-01T00:00:00Z","delete_policy":"retain","presence":"tracked"}
    ],
    "next_cursor":"","limit":20
  },
  "observed_at":"2026-11-24T00:00:00Z",
  "freshness":"current"
}`

const fixtureOverviewEnvelope = `{
  "api_version":"mcp-v1",
  "data":{"tasks":{"done":7,"pending":3,"failed":2},"queue_states":{"completed":9,"pending":3},"retryable":2,"media_retained":8,"cleanup_pending":1,"today_done":2,"today_failed":1,"today_basis":"created_at_local","uncertain_targets":0,"observed_at":"2026-11-24T00:00:00Z","progress_percent":null},
  "observed_at":"2026-11-24T00:00:00Z",
  "freshness":"current"
}`
