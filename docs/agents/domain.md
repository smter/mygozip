# Domain Docs

本仓库的领域文档：术语查 `GLOSSARY.md`，架构决定查 `docs/adr/`。动手改代码前，读与当前话题相关的部分。

## 探索之前先读

- 仓库根目录的 **`GLOSSARY.md`**，或
- 若存在根目录 **`GLOSSARY-MAP.md`**：它指向每个上下文各自的 `GLOSSARY.md`，读与当前话题相关的那几个。
- **`docs/adr/`**：读与即将改动的区域相关的 ADR。多上下文仓库里还要看 `src/<context>/docs/adr/`。

这些文件不存在时**静默继续**。术语或架构决定真正落定时再创建它们；能落定一件就补一件。

## 文件结构

单上下文仓库（本仓库采用）：

```
/
├── GLOSSARY.md
├── docs/adr/
│   ├── 0001-event-sourced-orders.md
│   └── 0002-postgres-for-write-model.md
└── src/
```

多上下文仓库（根目录存在 `GLOSSARY-MAP.md` 时）：

```
/
├── GLOSSARY-MAP.md
├── docs/adr/                          ← 系统级决策
└── src/
    ├── ordering/
    │   ├── GLOSSARY.md
    │   └── docs/adr/                  ← 上下文级决策
    └── billing/
        ├── GLOSSARY.md
        └── docs/adr/
```

## 使用词汇表的词汇

当输出里出现领域概念（票名、重构提案、假设、测试名），使用 `GLOSSARY.md` 中的术语；它明确回避的同义词一律换成表里的说法。

需要的概念还不在词汇表里，这本身是个信号：要么你在发明项目并不使用的说法（重新考虑），要么确实有缺口——记下来，等术语定下时补进 `GLOSSARY.md`。

## 写 ADR 与词汇表

- 术语定下来：在 `GLOSSARY.md` 加一行，写清它的意思和不用什么同义词。
- 架构决定定下来：在 `docs/adr/` 新建 `NNNN-<slug>.md`（四位编号递增），一份 ADR 只记一个决定：背景、决定、后果。

## 标记 ADR 冲突

如果输出与既有 ADR 矛盾，明确说出来并说明理由，让重开成为一次有记录的决定：

> _Contradicts ADR-0007 (event-sourced orders)，但值得重开，因为……_
