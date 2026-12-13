# 变更：默认英文 README，中文版改为 README-CN.md

1. `README.md` 已经改名为 `README-CN.md`（git mv）。在仓库根目录新建英文 `README.md`，内容完整翻译自 README-CN.md，章节结构和代码块保持一致。代码块里的中文注释也译成英文；命令、配置、路径保持原样。翻译要准确、简洁，不要添加原文没有的内容。
2. 英文 README 的第一行标题下方加语言切换行：`English | [简体中文](README-CN.md)`。在 README-CN.md 相同的位置加上 `[English](README.md) | 简体中文`。
3. 配置页、托盘这类 UI 文案目前是中文，英文 README 里提到界面上的按钮和提示时，写英文意思，并在括号里附上界面上的中文原文，例如 Connect (连接)。
4. Makefile 的 `make release`：zip 里同时放 README.md 和 README-CN.md，并同步更新注释。
5. SPEC.md 第 42 行把 "README.md（中文）" 改为 "README.md（英文）和 README-CN.md（中文）"。
6. 完成后运行 `make release` 确认 zip 里有两份 README，并检查两份 README 里的相对链接（LICENSE、assets/icon/...、README 互相链接）指向的文件都存在。最后输出改动的文件。
