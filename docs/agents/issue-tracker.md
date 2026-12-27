# Issue tracker: 本地 Markdown

本仓库的**票**（ticket，即工单）都存放在仓库内的本地 Markdown 文件里；票系统只使用本地文件。

## 位置与命名

- 一个功能或一个 effort 一个目录：`.scratch/<slug>/`
- 该 slug 的规格或用户给的设计规范（可选）：`.scratch/<slug>/spec.md`
- 票：`.scratch/<slug>/issues/NN-<slug>.md`，从 `01` 编号，一票一文件，方便按票领、按票关、按票追溯
- 探索地图：`.scratch/<slug>/map.md`；建法、票的类型和推进规则见 `map.md`

**两种票。** 带 `Type:` 的票是地图上的票（决策票或执行票）；不带 `Type:` 的是普通工单。一个 slug 建了 `map.md` 后，新开的票都是地图上的票；建图前已有的普通工单保持原样。地图上的票用 `Type` 区分类型，`Labels` 只用于可选的分类标签；普通工单的 `Labels` 按 `triage-labels.md` 带分类标签和状态角色。旧票 `Type: grilling` 按 `decision` 读。

## 票的头部

票必须自带可机读的状态位，任何人打开都能看出它开着还是关着。地图上的票：

```markdown
# <票名>

Status: open
Type: decision
Labels: enhancement
Blocked by: 01, 02

## Question

<这张票要回答的问题、要定的事或要做的活>
```

普通工单只写 `Status` 和 `Labels`（带一个分类标签和一个状态角色）：

```markdown
# <工单标题>

Status: open
Labels: bug, needs-triage

## Question

<问题或要做的事>
```

字段含义：

- `Status`：`open`（可开工）/ `claimed`（有人在做）/ `closed`（已关闭）
- `Type`：地图上的票必填，取值 `research` / `decision` / `prototype` / `task` / `build`，含义见 `map.md`；旧票 `grilling` 按 `decision` 读
- `Labels`：取值见 `triage-labels.md`；地图上的票只用于可选的分类标签，不套 triage 状态角色
- `Blocked by`：阻塞这张票的票的编号，逗号分隔；所列票全部 `closed` 才算解除阻塞
- `Claimed by`：认领时在头部加一行 `Claimed by: <人名或会话标识>`；`Status: open` 时省略。动工前先重读票头，把 `Status` 改成 `claimed` 并写上它——这是并发会话之间的软锁（本地文件不是原子锁），写后再读确认。释放认领（`Status` 改回 `open`）时删掉这一行。旧票 `Status: claimed` 但没有 `Claimed by` 时仍视为已认领；回收按 `map.md`「领票」规则（`Autonomy: delegated` 记录接管说明后自取，协同模式问用户）。

## 正文、答案与评论

- `## Question`：开票时写，问题或要做的事。
- `## Answer`：解票时写，结论、决定或做了什么；是这张票的**唯一权威结论**。地图上只放它的一行摘要。
- `## Closing note`：没有解的票被关闭时写（`wontfix`、重复、超出范围），说明原因。
- `## Comments`：可选的讨论与过程记录，新的一条追加在最上面。结论最后落进 `## Answer`。

关闭一张票：解出答案就把 `## Answer` 写好、`Status` 改成 `closed`；不解就写 `## Closing note`、`Status` 改成 `closed`。

当地图是 `Autonomy: delegated` 时，agent 自行解出的 `decision` / `prototype` 票必须在 `## Answer` 里标明「决定者：agent（授权见 map Notes）」；如果只是用户对某张票说了「你定」，标「决定者：agent（用户授权，见本票 ## Comments/对话）」。两种情况都写清理由、备选与依据；不得写成用户拍板或用户原话。协同模式其他情况仍由用户拍板，`## Answer` 记下用户的选择和理由。

## 写一张新票 / 找一张票

- 写新票：在 `.scratch/<slug>/issues/` 下按编号新建文件，按上面的格式写。用户报 bug、提需求这类具体事项，先开一张普通工单；探索性任务按 `AGENTS.md`「探索地图与自主探索」判断是否建图。
- 找票：用户通常直接给路径，或给 `<slug>#03` 形式的编号；按路径或编号读对应文件。给人看时用票名，链接包在名字里（见 `map.md`「按名字引用票」）。

## 归档

`.scratch/` 默认被 `.gitignore` 忽略，票不进版本历史。归档一个 slug 要同时满足：

1. 该 slug 下所有票都是 `closed`（没有 `open` 或 `claimed`）；
2. 该 slug 有地图时，地图 `Status` 为 `closed`（旧地图没有该字段时先补写）；
3. 用户当场明确说这个功能做完了/可以交付/可以归档，或地图 `Notes` 预先写明「完成后归档」/「完成即归档」。如果用户只授权 agent 判断「什么时候可以交付」但没有授权归档，停在可交付状态并告诉用户可以归档，不自动归档。

满足后，把该 slug 的 `.scratch/<slug>/` 和该 slug 尚未提交的相关代码一起提交：

```bash
git add -f .scratch/<slug>
git add <相关代码路径>
git commit -m "chore(.scratch/<slug>): archive completed tickets"
```

相关代码已经随票的状态变更提交过时，归档提交只带 `.scratch/<slug>/` 即可。票与旅程的留痕发生在归档这一刻；归档之前，版本历史里只有代码。
