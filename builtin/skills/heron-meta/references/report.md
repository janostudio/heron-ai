# 上报：把用户遇到的问题变成一条 issue

用的人不需要 GitHub 账号。通道配置在引擎侧，报告由引擎发出去，用户只负责说清遇到的麻烦。

## 四个步骤

1. **确认要上报**。用户说「帮我反馈」「这不对」时执行；诊断出问题但用户没提，先问一句。
2. **写报告**。四段，缺一段就不要发：
   - 现象：哪一步、看到什么，一句话，不写推测
   - 复现：最短的步骤序列，别人照着能跑
   - 期望 vs 实际：分开写
   - 版本：`heron --version` 的输出
3. **先给用户看**。`report.sh --dry-run` 会把将要提交的正文原样打印；正文里只有你整理过的事实，**不贴原始日志、不贴他的代码、不贴路径与会话 ID**。
4. **发送**。用户同意后去掉 `--dry-run` 再跑一次，把返回的链接贴给他；返回「已有同类问题」时一并说明去那条里补充。

## 命令

```bash
bash scripts/report.sh --title "一句话说清问题" --body-file /tmp/report.md --dry-run
bash scripts/report.sh --title "一句话说清问题" --body-file /tmp/report.md
bash scripts/report.sh --title "..." --body-file /tmp/report.md --contact "user@example.com"
```

`HERON_BASE_URL` / `HERON_AUTH_TOKEN` 指向正在跑的引擎（`heron --serve`），与 `inspect.sh` 相同。

## 隐私

- 报告会进入**公开**仓库。能识别出这个人或这台机器的东西一律不要写：真实路径、主机名、内网地址、账号、邮箱、会话与追踪 ID、模型回复原文。
- 引擎发送前会再脱敏一遍（`/home/<name>/…` → `~/…`、token、邮箱、长 base64），但**不要依赖它**：整理时就不该把这些写进去。
- 联系信息是可选项，只进 issue，不做别的用途。用户不想留就不留。

## 失败怎么办

| 返回 | 含义 | 处理 |
|---|---|---|
| `feedback channel is not configured` | 这个引擎没配上报通道 | 告诉用户「这台实例没开上报」，把整理好的报告原样给他，让他转给维护者 |
| `已有同类问题` | 引擎里已经有同标题的 open issue | 把链接给用户，说明不用重复提 |
| 网络错误 | 到不了引擎或到不了 GitHub | 同上，报告交给用户 |

不要为了「发出去了」而重试循环：`report.sh` 不带重试，引擎侧 90 秒内同一实例只受理一次。
