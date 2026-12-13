# GotoRelay Agent plugin

默认 42 项本地只读工具、四个可发现 Skills。独立显式启用的操作模式提供额外六个 typed 操作工具，覆盖 24 个受控业务动作（具体以实际授权能力为准）。原默认 manifest 不注入写入或 owner 凭据。配置见 config/LOCAL-STDIO.md，读契约 workflows/contracts.json，动作矩阵 workflows/operation-matrix.md 与 action-contract.json。tests/acceptance.py 在隔离数据与离线外部边界下完整验收两种 MCP 传输。未注册真实远程 Host、未部署生产。

另有独立 opt-in read:diagnostics（6 项）与 read:release（2 项），全部启用且实际授权时为 56 项工具；仍保留 24 种业务动作。见 workflows/diagnostic-contract.json 与 workflows/diagnostic-runbook.md。

v1.1 新增独立远程 OAuth 入口，默认仍为本地 stdio manifest；远程服务需单独配置、审核及部署授权。见 [OAuth gateway](oauth-gateway/README.md)，含 GitHub 单 owner 授权、Cloudflare Tunnel/Access 配置、离线测试、远程插件打包与回滚。实际 ChatGPT 连接尚未验证。
