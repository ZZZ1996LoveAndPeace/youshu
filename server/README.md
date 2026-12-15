# server

常驻服务入口：组合 core + mcp + web 为单二进制 `youshu-server`。
各平台打包（fnOS fpk、Docker、桌面壳）都包装这个二进制，差异只在
环境变量（数据目录、监听地址、口令来源）与生命周期脚本。配置见根 README。
