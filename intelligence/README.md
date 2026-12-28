# 独立降智检查

独立 Go 模块，单独构建和部署。界面、题目、音频、判分、重试和记录都在这里，修改它们不需要重新发布 Sub2API。

提交 intelligence 目录的修改会单独运行 Independent intelligence checks 工作流，测试并生成香港服务器可用的 Linux 二进制构件。Sub2 的更新流程仍只负责 Sub2 本身。

```sh
go test ./...
node test-ui.cjs
go build -trimpath -o sub2-intelligence .
./sub2-intelligence -config config.json
```

从 config.example.json 创建服务端配置。管理密钥只放在服务端文件中。监听地址默认 127.0.0.1:18321，反向代理将同域名的 /intelligence/ 转发到此端口，保留路径。配置文件权限设为 0600。

Sub2 的自定义菜单添加：名称为降智检查，页面地址为 https://sub2.nahida.bid/intelligence/；名称为请求去图，页面地址为 https://sub2.nahida.bid/intelligence/image-ingress/。两项都选择管理员可见并隐藏新窗口按钮。页面复用自定义菜单现有的登录令牌传递方式，先向独立服务换取 HttpOnly 会话，再移除地址中的令牌。每次操作都通过 Sub2 校验当前管理员身份，不信任网页里的用户编号。

请求去图页面可以启用追加提示词。提示词只会追加到最后一条用户消息的 content 末尾，数组内容追加文本块，字符串内容追加换行文本；系统指令、历史用户消息、工具定义和工具结果不受影响。页面显示去图请求的大小、耗时、来源 IP、脱敏 Key 尾缀和请求数量。

Sub2API 仅提供以下能力，全部要求完整管理员权限：

- GET /api/v1/admin/intelligence/accounts：不含凭证的账号及调度状态。
- GET /api/v1/admin/intelligence/models：模型列表，可用 account_id 指定账号。
- POST /api/v1/admin/intelligence/execute：指定 account_id、Responses body 和有限请求头，调用正常账号网关，返回状态及响应。请求认证、模型映射、代理和默认指令仍由 Sub2 处理。
- POST /api/v1/admin/accounts/ID/schedulable：已有账号调度开关接口。

测试请求只构造本次题目和必要媒体。音频的 OAuth 和公共 API 格式适配在独立服务完成。HTTP 错误、流内错误及不正确的识别结果都不会判为通过。

历史记录保存在 state_file。迁移时将原 /opt/sub2api/data/intelligence/state.json 复制到独立服务的数据目录，保留原文件作为备份。独立服务不会读取账号密钥或操作 Sub2 数据库。

所有测试都携带短指令 `Follow the user's instructions.`，避免空指令触发 Sub2 补入长默认前缀。专用要求（如 SVG 输出要求）保留在短指令之后。音频仍使用原有 4.5 秒 WAV，判分仍要求识别关键词和数字。

指纹测试以 Dubias 本体为准。官方 Go SDK 的固定源码在 third_party/dubias，调用其题目生成、Responses 请求构造、数字解析和评分接口；每轮三个随机多语言题目，每题一次请求。除共享短指令外，不携带工具或历史消息，Sub2 自身的默认转发策略照常生效。因指定账号转发返回完整响应，当前不在采够数字时提前截断上游流。

自动检查页提供服务端持久化开关。启用后每 7 分钟读取过去 7 分钟的普通使用记录，按账号去重，只保留已启用且可用的 OpenAI OAuth 账号，随机抽取最多 2 个，顺序用 `gpt-6.3-astra` 和 `low` 做一次声音测试。识别错误或 HTTP 400/422 明确表示不支持音频时关闭账号调度；超时、429、5xx、格式错误和空回复只记录异常。测试不进入普通使用记录，因此不会把自己算作业务活跃。停用通过 Sub2 原有 schedulable 接口执行，会正常失效调度缓存，不删除凭证、不自动重新启用。

声音测试记录与手动测试共用，自动检查页另保留最近 40 条判定和调度操作。开关文件为 `state_file` 加 `.auto-audio.json`，与测试记录分开，Sub2 更新不会覆盖。新安装默认关闭，启用后等待 7 分钟开始首轮；关闭会取消正在执行的自动任务。仅管理员可读写，沿用现有会话和同源检查。

参考库、SDK 和官方一致性样例固定在同一个 Git 提交。更新命令如下，随后运行上述测试并独立构建部署，无需更新 Sub2：

```sh
node update-dubias.mjs /path/to/dubias COMMIT
```
