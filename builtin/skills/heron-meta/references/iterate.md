# 动手：改一个键、验证、回滚

## 1. 先声明预期

改之前写清楚：**哪个事件的哪个字段会变**。例如：

> 把 `review` 的 `on_proceed` 从 `[finalize]` 改成 `from_record: Verdict`，
> 预期 `session.team_turn.ended` 的 `next.action` 从 `proceed`（固定目标）变成带 `routes` 选择，
> 且 `Verdict` record 缺失时落到 `default`。

写不出预期，就说明还没定位到可验证的那一层。

## 2. 写配置：用 Define 的 upsert

```text
Define(action=create_team, mode=upsert, spec={...})
Define(action=create_agent, mode=upsert, spec={name, body, tools, loop})
```

- `mode=create` 已存在则失败；`mode=upsert` 按 key 合并，**列表字段整体替换**（`tools.builtin`、`skills`、`rules` 是替换，不是追加）。
- 写完会立刻校验并发布，**下一轮生效**：当前这一轮仍用旧的那棵树。
- 本 Agent 的 `hitl.require` 里列了 `Define` 与 `Write`：调用会停在人工确认上，确认后才落盘。停住不是失败，不要绕道去用 shell 写文件。
- 不需要重启进程；另一个进程实例不会重新加载（多实例共享同一工作区时要注意）。

## 3. 验证三件套

```bash
heron --check-config            # 退出码 0 才算引用层面合法
# 再跑一轮真实输入，然后看这三个字段
#   session.turn.ended            -> stop_reason / awaiting
#   session.team_turn.ended       -> next.action / 去的谁
#   record 是否按预期出现
```

## 4. 回滚

改之前先记下原值（一行即可）。回滚就是把同一个键写回原值——**不要**用"删掉整个文件再重建"的方式回滚：那会把同一个文件里与本次无关的字段一起改掉。

## 5. 不要做的事

- 不要为了"让它跑通"放宽 `settings.json` 的 `permissions`：那是全局姿态，会同时影响所有 Team。
- 不要改自己的定义（本 Team 的 `AGENT.md` / `team.yml`）：这一轮的判据会被下一轮自己改掉，诊断基线就没了。
- 不要在用户只说"看看"的时候落盘。
- 不要一次改两个键，即使两个都很可疑：先改一个，看预期字段是否变化，再决定第二个。
