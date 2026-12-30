# 会话页面的浏览器回归用例

页面是 `internal/view/webassets/` 下三个文件，`go:embed` 进二进制，没有构建步骤。这意味着 `go test` 看不到它——渲染、token 门禁、输入框、实时事件流都只在浏览器里才存在。这个目录补的就是那一段。

不需要 heron 二进制，也不需要 `.agents` 目录：脚本自己起一个静态服务器供 `webassets/`，`/api/*` 由 fixtures 回答。**fixtures 全是合成数据**，不含任何真实会话内容。

## 跑

```bash
cd web-e2e
npm install
node run.mjs
```

`npm install` 会拉 `playwright`。若本机已有 chromium（`~/.cache/ms-playwright/chromium-*`），可以跳过下载并复用它：

```bash
PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install
CHROMIUM_PATH=~/.cache/ms-playwright/chromium-1234/chrome-linux64/chrome node run.mjs
```

输出：逐条 `PASS` / `FAIL`，末尾给通过数；报告写到 `results/report.json`（`ran_at` + 每条断言的实际值与期望值）。退出码 0/1，可直接用于门禁。

### 只跑一小部分

用例名就是 `run("<名字>", …)` 的第一个参数，按子串筛：

```bash
node run.mjs --list                              # 只列用例名，不启动浏览器
node run.mjs --only sidebar                      # 名字含 sidebar 的用例
node run.mjs --only "record:" --only "sidebar:"  # 多个 --only 命中任一即跑
ONLY="new session" node run.mjs                  # 环境变量写法（等价）
```

`--only` 也接受 `--only=<子串>`；没有任何用例命中时打印提示并退出码 2。

## 覆盖

| 用例 | 断言的东西 |
|---|---|
| token gate | 服务端 401 时弹登录框；填 token 后进列表并落到 localStorage |
| loopback without token | 服务端不要求 token 时**不**弹登录框（回环默认模式） |
| new session | 列表页有新建入口、表单默认收起、提交后请求体为 `{input}`、跳到 `/s/<新 id>` 并渲染出该会话 |
| sidebar: layout, collapse, config | 品牌独占一行、新建与搜索同排、标题两行截断带 tooltip、收起/展开按钮、底部「全局配置」入口与配置页（settings 全部段落 + 定义资产、默认值标记、权限枚举、编辑后 PATCH 只带改动的字段、无凭据） |
| sidebar: workspace stream pushes row changes without polling | 连接工作区状态流后，行状态与计数由 `snapshot`/`update` 原地更新，连接期间不再轮询状态接口 |
| sidebar: a hidden tab stops polling and asks again when visible | 页面隐藏时停止状态轮询、不拉列表；回到前台补问一次 |
| record: single agent | 发送者标签（单 Team 会话不重复 Team 名）、正文取 `reply` 而非信封、原始输出折叠默认收起、每条消息时间、回合计时只在末尾出现一次、工具行状态与输出、单个来源不单独折叠 |
| record: one request holds the newest page | 一次请求拿到最新的一页回合（`limit_turns`），不再按 `after_seq` 串行拉全量 |
| record: older turns load by scrolling | 首屏只渲染最新一页回合；滚到顶部按 `before` 取更早的一页，插入后视口不跳；没有单独的加载更早按钮块 |
| record: a folded turn brings its own process | 记录里被折叠的回合不等人点：页面自己从轮次端点取回过程，入口只在取回失败时留下 |
| record: a failed older page keeps the rest | 更早的一页取不到时保留已加载的回合，提示失败、不自动重试（滚离顶部再回来可重试），没有加载条 |
| record: switching views re-reads the open session | 切 tab 重新读当前会话并用新答案重绘（新事件不刷新页面就能看到）、只读当前会话不重新拉列表、连续切 tab 只发一次请求 |
| record: switching tabs returns to the transcript's place | 切到别的 tab 再切回「对话」时回到原来的滚动位置；原来贴着底部时切回仍贴着底部 |
| record: multiple agents | 发送者同时给出 team 与 agent（`default / coordinator`、`probe / terrain`、`facts / inspect`、`repo-info / inspect`、`analyze / analyst`）、工具按消息边界分成默认收起的折叠组（单个工具也折叠，摘要写出那次调用） |
| composer | Enter 发送、请求体 `{input}`、粘附件生成 chip、请求体 `attachments[].data_base64`、发送后停止按钮立刻接替发送按钮（同一个位置，不空窗） |
| composer: @ names a Team after the message is written | 正文写完再打 `@` 也能选 Team：按光标前的 @ 词触发，选中只替换那个词，前后正文保留；lifecycle isolated（路由不可派发）的绑定不出现在提示里 |
| composer: a failed Team list is retried, not cached | Team 列表拉取失败不写成空缓存：再输入一次会重新请求并给出列表 |
| live stream | 发送时出现 live 回合、工具行从「进行中」到「成功」并填入输出、team 派发行带 team 名、回合结束散去高亮并补耗时、agent 消息边跑边出现 |
| record: an answered approval stops reading as pending | 点了批准之后，回合里的审批行就地改成「已批准」；卡片改成确认态；卡片与输入框同宽、按钮落在右下 |
| record: dispatch and approval rows | 静态渲染同样画 team 派发行（带完成与耗时）与审批行（工具名 + 已批准/已拒绝），与 live 渲染一致 |
| live: an open turn keeps growing | 打开时会话已在跑：记录快照先渲染，流推送的后续工具与消息追加到同一回合，不重复画回合，回合结束后收起停止按钮 |
| chat: tool folds follow the message that led to them | 一个回合里消息与工具交错时，工具按消息边界分成多个折组（单个工具也折叠并写出工具名）；结束后整段过程（消息+工具）收进默认收起的「思考过程」折叠，只露最后一条结论 |
| chat: opens at the bottom, jump button returns | 打开会话落在底部、悬浮按钮按距底距离显隐、点击回到底部后收起 |
| markdown: a mermaid fence renders as a flowchart | `mermaid` 代码块画成 SVG 流程图（节点、边、虚线边、边标签），仍保留语言标签与复制源码按钮；不认识的 mermaid 语法退回普通代码块 |

`live stream` 的 SSE **不用 route mock**：mock 会把整个 body 一次吐出，页面在断言之前就跑完了，看不到任何中间态。所以本地 HTTP server 按 120ms 一帧真实地写，POST 也按住 2.2s 再返回，模拟同步接口的真实时序。

## 加用例

- 数据放 `fixtures/`：`sessions.json`（列表）、`record-*.json`（记录）、`stream.txt`（SSE 帧，`id:` + `data:` + 空行）
- 断言放 `run.mjs` 的 `run("名字", async () => { ... })` 块里，用 `check` / `checkEqual`
- 注意 `<details>` 折叠时 `innerText` 为空，读取里面的内容要用 `textContent`

## CI

已接入 `.github/workflows/ci.yml` 的 `web-e2e` job：装 Node 20、`npm ci`、安装
Chromium 后执行 `node run.mjs`。本地没有浏览器时可复用已安装的 chromium：

```bash
CHROMIUM_PATH=~/.cache/ms-playwright/chromium-1234/chrome-linux64/chrome node run.mjs
```
