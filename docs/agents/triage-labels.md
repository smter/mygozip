# Triage Labels

本表是**普通工单**（没有 `Type:` 的票）的标签约定；`Labels:` 行里写的是本表的字符串。地图上的票只用分类标签，用 `Type` / `Status` / `Blocked by` 推进，见 `issue-tracker.md`。

## 一、状态角色

| 规范角色 | 本仓库写法 | 含义 |
| --- | --- | --- |
| `needs-triage` | `needs-triage` | 待用户评估 |
| `needs-info` | `needs-info` | 等报告人补充信息 |
| `ready-for-agent` | `ready-for-agent` | 规格完整，可交给 AFK agent |
| `ready-for-human` | `ready-for-human` | 需要人来实现 |
| `wontfix` | `wontfix` | 不予处理 |

## 二、分类标签（沿用 GitHub 默认标签）

| 标签 | 含义 |
| --- | --- |
| `bug` | 有东西坏了 |
| `enhancement` | 新功能或改进 |
| `documentation` | 文档相关 |
| `question` | 需要澄清/答疑 |
| `duplicate` | 与已有工单重复 |
| `invalid` | 不是有效问题 |
| `wontfix` | 不予处理（同时是状态角色） |
| `help wanted` | 欢迎外部贡献 |
| `good first issue` | 适合新手入口 |

普通工单应同时带**恰好一个分类标签**和**至多一个状态标签**。状态标签冲突（例如同时挂 `ready-for-agent` 和 `needs-info`）视为异常：先向用户确认，再动。

## 三、开/关状态位

GitHub 类工单自带 open/closed 状态位，本地 Markdown 票没有。因此：

1. **首选**：读票头部的 `Status:` 行（`open` / `claimed` / `closed`）。
2. **缺失时按标签回退推断**：

| 观察到的情况 | 判定 |
| --- | --- |
| 有 `Status:` | 直接采信 |
| 无 `Status:`，且挂 `wontfix` / `invalid` / `duplicate` | 视为 **closed** |
| 无 `Status:`，且正文有 `## Answer` 或 `## Closing note` | 视为 **closed** |
| 无 `Status:`，且挂 `needs-info` | 视为 **open（阻塞在报告人）** |
| 无 `Status:`，其余情况 | 视为 **open；标签保持现状（尚未进入状态迁移）** |

3. 一旦按回退规则做出判定，**顺手把 `Status:` 行补上**，让下一个人不用再猜。

## 四、状态迁移

普通工单：未打标签的票先挂 `needs-triage`，之后可去 `needs-info` / `ready-for-agent` / `ready-for-human` / `wontfix`；`needs-info` 在报告人回复后回到 `needs-triage`。用户可随时覆盖；看起来反常的迁移先问再动。

每次迁移都同步更新 `Status:` 行；涉及代码改动时，按 `AGENTS.md` 工作规则 1 提交相关代码。

地图上的票不走这套状态角色：它们在 `Status` / `Blocked by` / `Type` 上推进，见 `map.md`。
