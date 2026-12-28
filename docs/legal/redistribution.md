# MyGoZip 许可与再分发核对（工程事实，非法律意见）

日期：2026-12-28；owner：redistribution-bom（task-114，票 68）；写入范围：`docs/legal/`、票 68、`tmp/redistribution-bom/`。
本文件不改代码、`native/manifest/NOTICE.md`、构建清单/脚本、根 LICENSE、GLOSSARY；结论是工程审计，不是律师意见或合规认证。

配套：
- [BOM.tsv](BOM.tsv)：逐组件/产物/作用域（runtime/build/test/WIP）、是否在实际 app 内、证据与缺口。
- [license-sources.tsv](license-sources.tsv)：核对过的上游许可文本 URL、SHA-256、字节数、本地副本与比对说明；抓取的文本保存在 `tmp/redistribution-bom/fetched-licenses/`。

## 1. 结论

**当前 release 候选 app（`tmp/native-ui-shell/release/darwin-arm64/MyGoZip.app`，2026-12-28 18:19 本地）没有携带任何许可文本、NOTICE 或源码获取说明。** 实际 `Contents/Resources` 只有 `AppIcon.icns`、`icon.png`、`bin/engine-worker`、`bin/NanaZip.Core.so`、`bin/engine-build.json`；`engine-build.json` 却引用 `licenses/NanaZip-License.md` 与 `licenses/Mile.Mobility-License.md`，这两个文件不在 app 内。内置 About/设置只显示“BOM/许可核验尚未完成”的文字，不展示许可文本、BOM 或源码链接（`internal/ui/dialogs.go:418-455`、`internal/ui/messages.go:603-604`）。

其他要点（均有下方实证）：
- 构建输出 `licenses/`（base 与 ZS 私有构建）只有 `NanaZip-License.md`、`Mile.Mobility-License.md`、`NOTICE.md`（base 更少，只有前两个）。**缺 LGPL-2.1、Apache-2.0、BSD-2/3、MIT 各组件文本、Go LICENSE/PATENTS、其版权声明与源码/重链材料**。
- app 是 **ad-hoc 签名且已失效**：`codesign --verify --deep --strict` exit 1（`a sealed resource is missing or invalid`），因为 3 个 worker 文件在签名后才拷入 `Contents/Resources/bin`；无公证票据（`xcrun stapler validate` 报告无 ticket），`spctl` 拒绝。
- 实际 app 的 `engine-worker` 来自 base 构建（Go `vcs=d5d518f+dirty`，builtAt `2026-12-28T04:44:44Z`，能力 63/26/17）；**不包含**已提交的 ZS 模块 e44（67/36/17），也不包含 WIP 的 NanaZip.Codecs（84/47）。
- app 二进制 `vcs.revision=1d6f880` 且 `vcs.modified=true`，不是当前 HEAD `d084e9b` 的干净构建；**无可复现的 release 产物**。
- `native/codecs-port`（NanaZip.Codecs WIP，task 100，未跟踪）、hash CAPI WIP（task 110，未提交）、Windows 运行路径都**未进入 app**；不得把已建成私有件当成已分发。
- 正式签名/公证、安装器（DMG/NSIS）、真实 Windows 验证均无证据；Windows 仅有 Wine 仿真与静态/编译材料。
- **不能写成“全项目 MIT”或“许可已合规”**：项目自有代码目标 MIT 但根 LICENSE 尚未落盘；上游/第三方必须保留各自许可（NanaZip 自有 MIT；SevenZip 文件夹 7-Zip License/LGPL 2.1+ 与 unRAR 限制；Brotli/Mile/MyGo/nlohmann 等 MIT；Kanzi/purego/GmSSL Apache-2.0；LZ4/xxHash/Lizard/LZ5 BSD-2；Zstd BSD-3 或 GPLv2；Go/x/*/typesetting 等 BSD-3/Unlicense）。

## 2. 实际产物与构建来源

| 对象 | 位置/哈希 | 说明 |
| --- | --- | --- |
| release app | `tmp/native-ui-shell/release/darwin-arm64/MyGoZip.app`；MyGoZip `6202353c...` 13,814,448 B；worker `197409e9...` 5,725,282 B；Core.so `b4af1eb0...` 3,413,744 B；manifest `ac4f7756...` 23,034 B | 与 base manifest 的 artifacts 逐项一致；manifest 平台/上游匹配 |
| out app | `tmp/native-ui-shell/out/darwin-arm64/MyGoZip.app`；MyGoZip 15,610,880 B（含 inspector） | 同一 worker/Core/manifest；非 release |
| postcommit-build | `tmp/native-ui-shell/postcommit-build/darwin-arm64/MyGoZip.app`；Go `bff615f+dirty` | 仅 debug 构建检查，`Resources` 无 `bin/`，不能作为运行候选 |
| ZS 私有构建 | `tmp/native-extended-codecs/build/darwin-arm64/bin/`；worker `59c3a99f...`、Core `dfd2b5c1...`、ZS `93583d16...` 2,347,176 B、probe `ad2c708a...`、lib `638cd315...` | 与 e44 manifest 全匹配；`flags.notBuilt=[NanaZip.Codecs, console]`；**未进 app** |
| CodecsPort WIP | `tmp/extra-read-formats-hashers/build/darwin-arm64/bin/NanaZip.Codecs.so` `a920b97a...` 1,757,760 B | `native/codecs-port` 未跟踪；`caps2`→`caps3` 报告 67/17→84/47（+17 格式/+30 hash）；无 manifest/许可目录 |
| Hash WIP | 未提交的 `native/engine`+`native/worker/hash*.go`+protocol/server+Go 侧文件 | 无提交、无产物/manifest；不在 app |

来源：`native/scripts/fetch-sources.sh:13-17` 固定 NanaZip tag `7.0.1935.0` → commit `b41904d1c7d5ea8401af91b107f8f6c9411d3df5`（annotated tag object `5a02ab42...`）、Mile.Mobility `e4f1c2eb...`；`build-macos.sh:20-35` 构建并写 manifest；`native/Makefile:32-47,68-90` 定义静态前端、Core 与 ZS。base 与 ZS 私有构建对同一源的 worker/Core/lib 哈希不同（构建非逐字节可复现；ticket 50/32），因此清单哈希只对当次构建成立。

重算核对（本次）：prepared source 文件数 4202 = manifest；Core 树 `67e8a678...`、ZS 树 `0e09682b...` 与 e44 manifest 一致；8 个 supportSources 全一致；base/ZS artifacts 与 ZS licenses 全一致；`NanaZip.Codecs` 树 `127a903d...`、`NanaZip.Universal` 树 `970ce5df...` 已算但不在 manifest 中。补丁 `12c9de07...`/`1e81f510...`、NOTICE `c5f61bcd...` 与 `manifest_source.json` 记录一致。

## 3. 作用域分界（runtime / build / test）

- **实际 app 运行时**：MyGoZip（自有代码+Go+mygo+purego+go-text/typesetting+x/sys+x/text）；`engine-worker`（Go+x/sys+x/text + 静态链接 NanaZip.Universal 的 7-Zip 前端 ~70 个源文件 + shim/C ABI/Mile.Mobility 头）；`NanaZip.Core.so`（270 SevenZip + 5 Extensions/ZSCodecs + 36 个 NanaZip.Codecs lib 文件 + LZFSE + RAR(unRAR 限制) + shim/Mile.Mobility 头）。见 BOM R01-R21、R10/R14/R15。
- **已建但不随 app 分发**：`NanaZip.ZS.Codecs.so`（Brotli/Kanzi/Lizard/LZ5 + 78 SevenZip + 支持对象）；`NanaZip.Codecs.so` WIP；`engine-probe`、`libNanaZipEngine.a`；Windows DLL/origin 材料。若将来分发，义务随产物走。
- **仅构建/测试，不进运行时 BOM**：Go 工具链与 `go.mod` 中**未链接**的模块（`go version -m` 只列 5 个依赖；`go.mod:12-20` 的 ProtonMail/go-crypto、circl、klauspost、ulikunitz/xz、rpm、x/crypto、x/image、typesetting-utils、testify 等不在二进制中；typesetting-utils 为测试/生成用）；Node/bun 与 JS 包（`package.json`、`bun.lock`、`node_modules` 22 个包；未跟踪；无任何 JS/web 资产在 app 内；`src/`、`index.html`、`vite.config.ts`、`dist/` 为未用 web 脚手架）；测试 oracle（7zz、RHash 1.4.7、Docker Debian、Python、Wine、MinGW 等）。不得把 JS 脚手架/测试工具混入 runtime，也不得把 `go.sum` 全量当运行依赖。
- **字体**：未打包任何字体；MyGo 使用系统原生字体（CoreText 等）与 `nativeFonts`，`go-text/typesetting` 做排版；MyGo 模块无 `.ttf/.otf`。系统字体不随包分发。
- **NOTICE 两处不准确**（`native/manifest/NOTICE.md`）：第 42-43 行称 worker 不需要额外 Go 模块，实际 `native/worker/go.mod` 依赖 `x/sys v0.50.0`、`x/text v0.43.0`；第 18-19 行称 Zstd/LZ4/xxHash 许可属于上游 notice，实际上游 `License.md` 只列 URL、不含其许可全文。

## 4. 许可义务与当前状态（按条文）

### 4.1 NanaZip MIT / 7-Zip License / LGPL-2.1-or-later

- `NanaZip-License.md:7-9`：NanaZip 自有源码（不含第三方、7-Zip 或其他 7-Zip 衍生）为 MIT；`:15-19`：`NanaZip.Core\SevenZip`、`NanaZip.Core\Extensions\ZSCodecs`、`NanaZip.ZS.Codecs\SevenZip` 等为 7-Zip License；`:24-25`：MIT 许可声明须随副本/实质部分保留；`:58-59` 为 MIT 的 notice 条件。`:70-170` 是 7-Zip License 正文：主许可 LGPL 2.1+（`:96-110`），部分代码 LGPL+unRAR（`:152-165`），LZFSE 的 BSD-3（`:113-149`）；`:88-89`“Redistributions in binary form must reproduce related license information from this file.” 当前 app **未携带该文件**。
- LGPL-2.1 §6（文本：`tmp/redistribution-bom/fetched-licenses/LGPL-2.1.txt`；sha256 `20e50fe7...`；GNU URL 见 license-sources L02）要求：给每份副本显著 notice（说明使用 Library、Library 及使用受本许可约束）、附许可副本、执行时显示版权声明的要包含 Library 版权与许可指引；并满足 (a) 附 Library 完整对应源码 + 可重链的 work 对象/源码、(b) 合适的共享库机制（用户可用接口兼容的修改版替换）、(c) 至少三年书面要约、(d) 同址提供、(e) 已交付材料 之一。**当前没有任何一项材料随包**：无许可副本/notice、无源码或书面要约、无可重链对象；`engine-worker` 还静态链接 ~70 个 7-Zip 源文件（`NanaZip.Universal.Console.vcxproj` 81 个 ClCompile 全在 `SevenZip`，`Makefile:32-34,68-71,86-90` 排除 11 个 UI/Console 后静态链接）。这只是条文与工程事实，是否满足 §6 由法务判断。

### 4.2 unRAR restriction（RAR 只读）

- 条文（`NanaZip-License.md:152-165`）：unRAR 源码不得用于重建 RAR 压缩算法；以单独或作为其他软件一部分分发修改后的 unRAR 源码被允许，但**必须在文档和源码注释中明确声明该代码不得用于开发 RAR（WinRAR）兼容压缩器**。
- 源码注释已在 `Rar1Decoder.cpp:2-3`、`Rar5Decoder.cpp:2-3`（“According to unRAR license, this code may not be used to develop a program that creates RAR archives”）；`Rar2Decoder`/`Rar3Decoder`/RAR handlers/crypto 亦在 `NanaZip.Core.vcxproj:133-134,225-230,246-248` 编入 `NanaZip.Core.so`（字符串可见 `Rar5`/`Rar1`）；`NanaZip.ZS.Codecs` 与 Console 不编 RAR（vcxproj 计数 0）。
- 产品只提供 RAR 读取/解压，不创建 RAR（catalog/UI 身份为只读；`Gate` 不支持 RAR 写）；但 app 未携带含该声明的文档。NanaZip 上游 `License.md:88-89` 的“二进制再分发须复制相关许可信息”也要求把该限制带进分发物。**需在发布文档与（若分发的）源码/notice 中明确写出；当前缺口。**

### 4.3 Apache-2.0（实际 app 已含：purego；ZS：Kanzi；WIP：GmSSL、BLAKE3 可选路径）

- §4 条件（`Apache-2.0.txt:90-120`，sha `cfc7749b...`）：(a) 给接收者许可副本；(b) 修改文件加显著变更说明；(c) 保留版权/专利/商标/归属声明；(d) 若作品含 NOTICE 文件，分发物须以可读副本包含其归属声明。
- 实际 app 内含 **purego v0.11.1（Apache-2.0，模块 LICENSE 存在、无 NOTICE）**，app 却无 Apache-2.0 文本；ZS 内 Kanzi 40 个源（`Kanzi/Context.hpp:1-11` 声明 Apache-2.0，Copyright 2011-2026 Frederic Langlet；未见 NOTICE 文件，vendored 目录与上游根目录抓取均未见；上游 tag/commit 未单独固定）；WIP 的 GmSSL SM3（`sm3_arm64.c:1-7`）与 BLAKE3 的 Apache-2.0 选项同。
- 目前未识别到对 Apache-2.0 源文件的修改（codecs-port 补丁改的是 NanaZip.Codecs 的 Ufs/Romfs/WebAssembly/ElectronAsar/Zfs/Pri 与 Codecs 包装，非 Kanzi/GmSSL/purego 源）；若未来改动须满足 §4(b)。

### 4.4 BSD-2 / BSD-3

- BSD 文本要求：源码再分发保留版权/条件/免责声明；**二进制再分发须在文档和/或随附材料中复制版权声明、条件列表与免责声明**（例：`Zstd-LICENSE.txt:10-15`；LZ4/xxHash/Lizard/LZ5 源码头同样）。
- 编译进实际 `NanaZip.Core.so` 的：LZ4（`lz4.c` 等 3 个，BSD-2；Copyright Yann Collet；注意上游 LZ4 LICENSE 说 lib 为 BSD-2、programs 为 GPL-2.0，我们只用 lib 文件）、xxHash（BSD-2；Copyright 2012-2023 Yann Collet）、Zstandard 32 个文件（BSD-3 或 GPLv2；需选定 BSD-3 路径并记录）、LZFSE（Apple BSD-3，全文在 `NanaZip-License.md:113-149`）。实际 app 内 Go 依赖 x/sys、x/text 及 Go 运行时为 BSD-3；go-text/typesetting 为 Unlicense OR BSD-3（LICENSE 双文本）。
- ZS 另有 Lizard/LZ5（BSD-2）与 hist.c；WIP 另有 RHash（vendored 头 ISC/MIT 式）、BLAKE3（CC0/Apache-2.0）等。**当前所有输出均未包含这些组件的版权/条件/免责声明文本**；仅 `NOTICE.md` 一行摘要不够。

### 4.5 MIT

- MIT（NanaZip 自有、Brotli、Mile.Mobility、Mile.Json、nlohmann/json、MyGo）要求版权声明与许可声明随副本/实质部分保留。实际 app 缺全部对应文本。项目自有代码目标 MIT 但根 `LICENSE` 不存在、`THIRD_PARTY_NOTICES` 不存在。
- Brotli 源码头写“See file LICENSE”，但 prepared NanaZip 树无 Brotli LICENSE；Mile.Mobility 文本仅在构建输出 licenses 目录；Mile.Json/Mile.Windows.Helpers/nlohmann 文本问题见 4.6。

### 4.6 NuGet/第三方版本固定与哈希

- **Mile.Json 1.0.1057**：`native/codecs-port/third_party/mile-json/Mile.Json.nuspec` 只有 id/version/repository URL，无 git commit；NuGet flatcontainer 的 nuspec 抓取成功（sha `662ce9df...`）；nupkg sha256 `65102331...`；仓库副本 5 个文件与解包内容逐字节一致（`Mile.Json.h` `724bcd74...`、`Mile.Json.cpp` `c76821d8...`、`json.hpp` `9741feb5...`、nuspec `5254bbae...`、License `f9386d41...`）。包内有 `.signature.p7s` 但**未验证签名**；provenance 只到“版本+包哈希”。
- **Mile.Windows.Helpers 1.0.1485**：nupkg `6f9cb81a...`；License `f9386d41...`；codecs-port 的 `include/Mile.Helpers.CppBase.h:1-6` 声明为 1.0.1485 的可移植子集；仅版本固定，无 git commit。
- **nlohmann/json 3.12.0** 内嵌于 Mile.Json 的 `json.hpp`（sha `9741feb5...`）：文件头只有 SPDX/版权（`:1-7`），无 MIT 全文；`native/codecs-port/third_party/mile-json/` 无 nlohmann 许可文件。
- **vendored 于 NanaZip tag 的第三方**（Brotli、Kanzi、Lizard、LZ5、LZ4、xxHash、Zstd、BLAKE3、GmSSL、RHash 等）：没有各自独立版本/commit pin；来源是 NanaZip `b41904d` 的源码树（树哈希/文件哈希见 manifest 与重算），外部抓取的许可文本来自各自 master/main，**未验证与 vendored 版本逐字一致**（NanaZip License 与 Go 工具链除外）。
- **RHash**：上游 `COPYING` 为 BSD Zero Clause（sha `953e55...`），vendored 头为 ISC/MIT 式（`byte_order.c:1-15`、`blake2b.c:1-16`）；保留 vendored 头为准确 notice；vendored RHash 版本未识别。
- **来源哈希摘要**：NanaZip tag `7.0.1935.0`（tag object `5a02ab42...`）→ commit `b41904d1...`；prepared files=4202；patches `12c9de07...`/`1e81f510...`（overall `5cf93de7...`）；Core 树 `67e8a678...`、ZS 树 `0e09682b...`、8 个 support 文件与 base/ZS artifacts、ZS licenses 已重算匹配 manifest；`NanaZip.Codecs` 树 `127a903d...`、`NanaZip.Universal` 树 `970ce5df...` 为本次计算（manifest 未记录）；Mile.Mobility commit `e4f1c2eb...`，其 header 子目录树 `d9131a34...`（本次计算）。

## 5. LGPL 动态库替换 / 重编机制（仅工程事实）

- **动态部分**：`NanaZip.Core.so` 是独立共享库（`otool -L` 只依赖系统 `libSystem/libc++`），由 worker 的 `LoadCodecs` 按文件名在 moduleDir 加载（`LoadCodecs.cpp:88-93`；`patches/0002...:97-125`）；`NanaZip.ZS.Codecs.so`、`NanaZip.Codecs.so` 仅在文件存在时加载（非 Windows），缺失不算错（`patches/0002...:101-125`）。`NanaZipEngine.cpp:691-717` 的 `nz_initialize` 设置 moduleDir 并调用 `codecs->Load()`。
- **静态部分**：`engine-worker` 静态链接 `NanaZip.Universal` 的 7-Zip 代码（~70 源文件；`Makefile:32-34,68-71,86-90`）。替换 Core.so **不能**替换这部分；需重编 worker。
- **清单完整性**：host 握手校验 `bin/engine-worker` 与 `bin/NanaZip.Core.so` 的 sha256/字节数对 `engine-build.json` 的 `artifacts`（`internal/enginehost/worker.go:1455-1501`）；`engine-build.json` 还必须与 worker 内嵌 source manifest 一致（`native/worker/manifest.go:61-97`；`worker.go:1420-1454`：tag/commit/tagObject、patch 列表、ABI、live capabilities）。**清单本身没有签名**；修改 app 内 `engine-build.json` 的 artifacts/ capabilities 在技术上可行（重新构建产物哈希会变）。host 不校验 ZS.so/Codecs.so 的哈希，但 live capabilities 必须等于清单 capabilities；加入 ZS/Codecs 会改变能力，需同步清单。
- **签名**：当前 app 为 ad-hoc 且已因签名后拷入 worker 失效；修改 bundle 内任何 .so/清单都会使签名失效，需要重新签名（正式 Developer ID 签名/公证同样如此）。ad-hoc 可本地重签但无公证；正式分发需 operator 凭据。
- **源码/构件**：仓库有 `fetch-sources.sh`（联网按 tag/commit 取上游 + 打补丁）、`build-macos.sh`、`Makefile`、补丁、`write-build-manifest.mjs`，但没有随包源码、书面要约、重链对象或替换/重签说明。重编产物哈希与现有不同（非逐字节可复现），替换者必须重新生成清单并重签。
- **判断**：工程上“有源码时可重编 → 更新清单 → 重签”可行；但**当前分发物没有提供源码/要约/说明**。这些机制是否满足 LGPL 2.1 §6(a)/(b)/(c)（尤其静态链接部分与清单哈希/签名是否构成“合适共享库机制”或需提供可重链材料）是法务判断，本审计不下结论。

## 6. 再分发 checklist（当前状态）

- [ ] app/Resources 实际携带：`NanaZip-License.md`、`NOTICE`、LGPL-2.1 文本、Apache-2.0 文本、各 BSD-2/3 文本与版权、各 MIT 文本与版权、Go LICENSE+PATENTS、Mile 系列、ZLIB 等（按最终产物集合）。**当前均无。**
- [ ] 组件级 NOTICE 覆盖实际二进制内容：worker 静态 7-Zip 前端、Core 的 7-Zip/RAR/LZFSE/Zstd/LZ4/xxHash、Go 运行时与 5 个 Go 模块、purego、Mile.Mobility；并修正 `native/manifest/NOTICE.md:18-19,42-43`。**当前 NOTICE 未进 app 且两处不准确。**
- [ ] unRAR restriction 声明出现在分发包文档与源码注释中（源码注释已有；文档未随包）。
- [ ] LGPL 源码/重链材料或合法要约、替换/重签说明；以及静态前端与动态 .so 的分别处理。**未提供。**
- [ ] 选定并记录双许可选择（Zstd BSD-3 vs GPLv2；BLAKE3 CC0 vs Apache-2.0；go-text/typesetting Unlicense vs BSD-3）。**未记录。**
- [ ] 应用内 About/许可/BOM 入口展示真实文本/来源；`registry.go:1269` 与 UI 对齐。**未实现。**
- [ ] ZS/Codecs/Hash 进 app 前：manifest、capabilities、licenses 目录、组件文本、独立互验全部更新；不得只在私有 build 声称完成。**pending。**
- [ ] Windows：真实构建/运行、签名、安装器与完整 license 集（官方 MSIX 与 source-built 的再分发条款/文本、NanaZip-ReadMe 不是许可）。**未知。**
- [ ] 从干净提交构建 app，把 worker/模块/许可全部放入后再签名；`codesign --verify --deep --strict` 通过；Developer ID 签名+公证+staple；安装器。**未完成（ad-hoc、签名失效、无公证/安装器）。**
- [ ] 根 LICENSE（MIT 目标）与 `THIRD_PARTY_NOTICES`；若发布源码仓库，含 `docs/legal` 与第三方源文本（`native/codecs-port/third_party/mile-json` 的 nlohmann 文本等）。
- [ ] 第三方来源固定：为 vendored 库记录可从 NanaZip tag 复现的版本/文件哈希；NuGet 包记录版本+包哈希+签名验证；license 文本按 vendored 版本核对。**部分完成（NanaZip tag/Go/module/NuGet 包哈希已核；vendored 库版本与外部文本一致性未核）。**

## 7. 缺口与建议 fix owner（本次未修；由 root 决定另立 owner/任务）

| ID | 缺口（具体路径） | 证据 | 建议 owner |
| --- | --- | --- | --- |
| G1 | app 无任何 license/NOTICE/source offer；`engine-build.json` 引用不存在的 `licenses/*` | `tmp/native-ui-shell/release/.../Contents/Resources` 列表；manifest `ac4f7756...` | release/packaging 新 owner（先于任何发布） |
| G2 | 构建输出 licenses 缺 LGPL-2.1/Apache-2.0/BSD/MIT/Go 等全文与版权；`write-build-manifest.mjs:109-116` 只拷 3 文件；`resources/.gitignore` 忽略 licenses | base/ZS `licenses/` 列表；L01-L26 | release/license-bundle owner（可并入 G1） |
| G3 | `native/manifest/NOTICE.md:18-19,42-43` 不准确；且未进 app | NOTICE 行号；worker go.mod | native/release owner |
| G4 | app 从 dirty `1d6f880` + base worker `d5d518f` 构建；落后于 HEAD；manifest 63/26/17 vs e44 67/36/17 | `go version -m`；manifest notBuilt | native-ui/release owner + root Git 窗口 |
| G5 | ad-hoc 签名因签名后拷入 worker 而失效；无公证/安装器 | `codesign --verify` rc=1；`stapler validate` | native-ui/release + operator（Developer ID/公证凭据） |
| G6 | ZS 模块未进 app；进 app 前需全文许可、manifest/capabilities 同步 | B01-B07；e44/95 | native-extended-codecs + release |
| G7 | CodecsPort WIP 缺 manifest/licenses；Mile.Json/nlohmann/RHash/BLAKE3/GmSSL/Mile.Windows.Helpers 文本/provenance | `native/codecs-port/` 未跟踪；B08-B15；S01 | task 100 owner（extra-read-hashers）+ release |
| G8 | Hash WIP 未提交、无产物/manifest；贡献新 CAPI/worker 代码 | git status/diff；B18 | task 110 owner（native-hash-checksum） |
| G9 | Windows 许可集不足（仅 3 文件）、无真实 Windows/签名/安装器；官方 MSIX 再分发未定 | `native/windows/release-pin.json:34-165`；README | windows owners + release + operator |
| G10 | About/许可/BOM UI 未实现（note vs registry 承诺） | `dialogs.go:418-455`、`registry.go:1269` | UI + legal/release owner |
| G11 | 根 LICENSE / THIRD_PARTY_NOTICES 未落盘（MIT 目标） | `git ls-files` 无根 LICENSE | root/lead |
| G12 | 无 LGPL 源码要约/重链/替换/重签文档 | 第 5 节；`fetch-sources.sh`、`build-macos.sh` | release + legal（法务判断）+ operator |

## 8. 未审查 / 未知（不是法律结论）

- 法律定性：LGPL 2.1 §6 是否因“源码/要约/重链缺失、静态前端、清单哈希检查、重签要求”而不满足；静态链接的 NanaZip.Universal 部分是否构成 derivative；unRAR 限制对产品/分发/营销的影响；Apache/BSD/MIT notice 是否“充分”；源码 offer 的形式与期限；商业/闭源分发、专利/商标/名称；App Store/MAS 沙盒与公证。以上均需法务/operator，不由本审计判定。
- 第三方 vendored 库的精确上游版本/commit 与许可文本逐字一致性未核（仅 NanaZip tag、Go 工具链、Go 模块、Mile.Json/Mile.Windows.Helpers 包内容做了哈希核对；其余外部文本取自 upstream master/dev，不是 vendored 版本）。Kanzi NOTICE 状态、RHash 版本、GmSSL 版本、BLAKE3 选择未定。
- NuGet 包签名（`.signature.p7s`）未验证；Mile.Json 无 git commit pin；`Mile.Json.nuspec` 与 NuGet 返回 nuspec 存在换行差异（内容字段相同）。
- Windows 真实机器/ARM64 运行、MSIX 安装/UI、Authenticode/NSIS、干净机 SmartScreen/Gatekeeper 未验证；official MSIX 的再分发条款未审。
- 未逐文件审计 `tmp/` 的全部试验产物（仅相关 build/manifest/licenses/app）；未审计测试 oracle 的许可（它们不分发）；未审计 `dist/` 旧 web 产物与 `node_modules`（均不随 app 分发）。
- 未执行任何用户数据操作；未运行/安装 app；未购买证书、未发布、未提交。

## 9. 复跑与证据

本次命令与结果（均在仓库根；未改代码）：
- `find tmp/native-ui-shell/release/darwin-arm64/MyGoZip.app -iname '*licen*' -o -iname '*notice*' ...` → 空（仅 `_CodeSignature/CodeResources` 路径本身命中 `Resources` 字样）。
- `codesign --verify --deep --strict <release app>` → **exit 1**（sealed resource missing/invalid；列出新增的 `bin/engine-build.json`、`bin/engine-worker`、`bin/NanaZip.Core.so`）；`codesign -dv` → `Signature=adhoc`、`TeamIdentifier not set`；`xcrun stapler validate` → no ticket；`spctl --assess` → rejected。
- `go version -m`：app `vcs.revision=1d6f880...`、`modified=true`、5 个依赖；worker `vcs.revision=d5d518f...`、`modified=true`、x/sys+x/text+mygozip；otool -L 仅系统库。
- 重算：4202 files；Core/ZS 树哈希与 e44 manifest 一致；8 support 文件一致；base/ZS artifacts、ZS licenses 全一致；app manifest 的 worker/Core 哈希与 base manifest 一致（base 的 `engine-probe`/`lib` 不在 app）。
- `git status --short`：`native/codecs-port/`、`native/worker/hash*.go`、`internal/hashservice/` 等未跟踪，`native/engine`/`worker/protocol.go` 等已修改；`native/codecs-port/scripts/build-codecs-port.sh` 自述不写 shared build/resources/worker，manifest 集成是后续步骤。
- 网络抓取的许可文本（NanaZip tag、Apache-2.0、LGPL-2.1、Go、Brotli、Kanzi、LZ4、xxHash、Zstd、lizard、nlohmann、BLAKE3、RHash、littlefs、Mile）保存于 `tmp/redistribution-bom/fetched-licenses/`；仅作数据使用。
- 证据日志/中间输出在 `tmp/redistribution-bom/`；票见 `.scratch/mygozip-implementation/issues/68-redistribution-bom.md`。

**Git 窗口**：本任务只新增 `docs/legal/BOM.tsv`、`docs/legal/redistribution.md`、`docs/legal/license-sources.tsv`；未 stage/commit，票 68 在 ignored `.scratch`。请 root 给只含这三个文件的 Git 窗口并复核 diff 后提交。
