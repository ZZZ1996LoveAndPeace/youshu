# mcp

MCP streamable-HTTP 服务层，挂载在 `/mcp`。Bearer token 细粒度权限：
`mail:read`（查/读）/ `mail:organize`（整理标记、移动删除归档、同步、草稿）/
`mail:send`（直接发信，高危）/ `mail:purge`（彻底删除，高危，不被其他权限隐含）。

`list_accounts` 带协议、IDLE/同步状态与最近新邮件时间；POP3 账号的整理
仅本地生效，工具描述与结果中明示。token 来源：数据库（界面「设置中心 →
AI / MCP 接入」生成，只存哈希）或环境变量
`YOUSHU_MCP_TOKEN_READ/ORGANIZE/SEND/PURGE`。
协议：initialize / tools/list / tools/call / ping。
