# mcp

MCP streamable-HTTP 服务层，挂载在 `/mcp`。Bearer token 三档权限：
`read`（list/search/read）< `organize`（+ mark_read/mark_unread/sync）< `send`（预留发信）。

token 来源：数据库（界面「设置」生成，只存哈希）或环境变量
`YOUSHU_MCP_TOKEN_READ/ORGANIZE/SEND/PURGE`。协议：initialize / tools/list / tools/call / ping。
