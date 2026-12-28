# MyGoZip 源码重建、替换与对应源码说明（工程记录，非法律意见）

日期：2026-12-28；owner：license-bundle-source（task-115，票 69）；写入范围：本文件、`native/licenses/`、`native/scripts/collect-license-bundle.mjs`、根 `LICENSE`/`THIRD_PARTY_NOTICES.md`、票 69、`tmp/license-bundle-source-offer/`。本文件是工程记录与可执行步骤，不是律师意见、不是合规认证，也不代替发布前的法务/operator 审核。

**状态与边界**：本文件不声称对应源码已随当前 app 或当前仓库发布；对应源码由打包单元 task-116 组装、由 task-117 独立验证。114 审计的 release 候选（从旧 dirty `1d6f880` 构建、ad-hoc 签名在拷入 worker 后失效）不是正式发布物，也不是法务认可；以后重建干净、重签或补许可，都不自动等于通过法务审核，也不改变“正式签名/公证/发布需 operator 凭据与决定”的门。本文件不作出三年书面要约，不依赖尚未确定的远程仓库 URL，不购买证书，不默认网络发布，不修改用户文件。

配套：`THIRD_PARTY_NOTICES.md`（组件通知）、`native/licenses/manifest.json`（文本/来源/哈希清单）、`native/scripts/collect-license-bundle.mjs`（校验与打包脚本）。

## 1. 运行产物与源码的对应关系

以下计数由 `native/Makefile`、上游 `.vcxproj` 与 `native/scripts/build-macos.sh` 的编译规则和实际源码树核对得出，证据文件哈希记录在 `native/licenses/manifest.json` 的 `buildEvidence`/`sourceFiles`。

| 运行产物 | 源码组成（实际编译输入） | 许可要点 |
| --- | --- | --- |
| `Contents/MacOS/MyGoZip` | 仓库根 Go 模块（`main.go`、`internal/**`、`assets/**` 等）静态链接 Go 1.27.3 运行时与模块 `github.com/egoist/mygo v1.0.0-beta.17`、`github.com/ebitengine/purego v0.11.1`、`github.com/go-text/typesetting v0.3.5`、`golang.org/x/sys v0.50.0`、`golang.org/x/text v0.43.0` | MyGoZip 自有 MIT；Go/x 系列 BSD-3 + Go PATENTS；mygo MIT；purego Apache-2.0；go-text Unlicense OR BSD-3。见 `native/licenses/manifest.json` 的 `MyGoZip` artifact 映射。 |
| `Contents/Resources/bin/engine-worker` | **静态前端 70 个源文件**：68 个 `SevenZip` 源文件（`NanaZip.Universal.Console.vcxproj` 81 个 `ClCompile` 去掉 4 个 Windows-only 与 11 个 Console UI 文件后剩 66 个，再加 `SevenZip/CPP/Common/MyWindows.cpp`、`SevenZip/CPP/Windows/Synchronization.cpp`）+ `native/shim/K7Base.cpp` + `native/engine/NanaZipEngine.cpp`；链接为 `libNanaZipEngine.a`，再由 Go+cgo worker（`native/worker/*.go`）链接；另含 Go 运行时、`golang.org/x/sys`、`golang.org/x/text` 与 Mile.Mobility 头文件 | 68 个 `SevenZip` 文件是 7-Zip License（LGPL-2.1+，无 RAR 代码）；`K7Base.cpp`/`NanaZipEngine.cpp` 与 Go worker 是 MyGoZip MIT；Go/x 系列 BSD-3；Mile.Mobility 头 MIT。worker 不编译 RAR 与 LZFSE。 |
| `Contents/Resources/bin/NanaZip.Core.so` | **313 个源文件**：275 个 `NanaZip.Core.vcxproj` 文件（270 个 `SevenZip` + 5 个 `Extensions/ZSCodecs`）+ 36 个 `NanaZip.Codecs` 库文件（32 个 Zstandard + 3 个 LZ4 + 1 个 xxHash）+ `MyWindows.cpp` + `native/shim/K7Base.cpp` | 7-Zip License（LGPL-2.1+；含 unRAR 限制的 RAR1/2/3/5 解码器与 crypto；含 LZFSE BSD-3）；LZ4/xxHash BSD-2；Zstandard BSD-3（选用）；Mile.Mobility MIT；shim 为 MyGoZip MIT。 |
| `Contents/Resources/bin/NanaZip.ZS.Codecs.so` | **172 个源文件**：`NanaZip.ZS.Codecs.vcxproj` 的 164 个文件（78 个 `SevenZip` + 35 个 Brotli + 40 个 Kanzi + 8 个 Lizard + 3 个 LZ5）+ 8 个支持对象（`MyWindows.cpp`、`StringConvert.cpp`、`UTFConvert.cpp`、3 个 LZ4、1 个 xxHash、`Zstandard/compress/hist.c`） | 7-Zip License（LGPL-2.1+；无 RAR）；Brotli MIT；Kanzi Apache-2.0；Lizard：3 个文件 BSD-2，5 个 `Lizard/entropy/` FSE/HUF 文件 BSD-3 OR GPLv2（选 BSD-3）；LZ5 BSD-2；LZ4/xxHash BSD-2；Zstandard hist BSD-3（选用）。 |
| `Contents/Resources/bin/NanaZip.Codecs.so` | **120 个编译条目**：`NanaZip.Codecs.vcxproj` 的 104 个（47 个 NanaZip 自有 + 56 个第三方 + 1 个 Mile helper）+ 8 个 `@core` 7-Zip 支持文件（`MyWindows.cpp`、`Sha1*.c`、`Sha256*.c`、`Sha512*.c`、`CpuArch.c`）+ `Mile.Json.cpp` + 2 个 Mile.Mobility + 5 个 `native/codecs-port` 端口/overlay 文件；另有只被包含的头文件（`Mile.Json.h`、`json.hpp`、`Mile.Helpers.CppBase.h` 等） | NanaZip 自有 MIT；7-Zip License（8 个支持文件）；BLAKE3 CC0-1.0 OR Apache-2.0；FreeBSD UFS 头 BSD-3 / BSD-2 AND BSD-3；GmSSL SM3 Apache-2.0；LZ4/xxHash BSD-2；Zstandard BSD-3（选用）；RHash 逐文件许可；Mile.Json/nlohmann MIT；Mile.Windows.Helpers/Mile helper MIT；Mile.Mobility MIT；端口/overlay 为 MyGoZip MIT（被改的上游文件保留上游许可）。 |

生产注册边界：`NanaZip.Codecs.so` 生产注册 15 个只读格式 + 30 个 hashers（合计能力 82 formats / 36 codecs / 47 hashers）；WOF 与 Windows Storage Spaces 因无 portable fixture 编译出注册（源码保留），SxS 因需要 Windows `compressapi` LZMS/msdelta 不注册；只有 `MYGOZIP_CODECS_INCLUDE_UNVERIFIED=1` 的私有实验构建才包含 WOF/Storage Spaces。历史 17 只读格式（84 formats）是实验构建，不是生产包。

## 2. 构建环境与前置

- macOS arm64；`xcrun clang` / `xcrun clang++`（Xcode Command Line Tools）；`make`、`ar`、`shasum`、`tar`。
- Go `go1.27.3`（`go.mod`、`native/worker/go.mod` 与 GOROOT 一致）；root 构建用 `go tool mygo build`（`go.mod` 的 `tool` 指令）。
- Node（当前证据用 Node 24）仅用于 `native/scripts/write-build-manifest.mjs` 与 `native/scripts/collect-license-bundle.mjs`。
- `git` 仅在首次 `fetch-sources.sh` 联网拉取 NanaZip/Mile.Mobility 时需要；若源码包已带 prepared 树且 marker 命中，`fetch-sources.sh` 为 no-op（见 §6）。
- 不需要 Developer ID/公证凭据即可做本文件的 ad-hoc 开发构建；正式签名/公证/安装器是后续 operator 门，不在本文件执行。

## 3. 从源码构建当前检查点

在仓库根：

```sh
sh native/scripts/fetch-sources.sh        # 固定 NanaZip 7.0.1935.0 @ b41904d1… + Mile.Mobility e4f1c2eb… + patches 0001/0002
sh native/scripts/build-macos.sh          # fetch-sources + make all + go build worker + dump capabilities + write-build-manifest
```

`build-macos.sh` 默认输出到 `tmp/native-engine-worker/build/darwin-arm64/`：

```text
bin/engine-worker           # Go+cgo worker，静态链接 libNanaZipEngine.a
bin/NanaZip.Core.so         # 动态加载
bin/NanaZip.ZS.Codecs.so    # 动态加载
bin/NanaZip.Codecs.so       # 动态加载
bin/engine-probe            # 构建/测试件，不随 app 分发
bin/engine-build.json       # 构建清单（此步尚未嵌套签名）
lib/libNanaZipEngine.a      # 静态 C ABI 库
licenses/                   # 构建脚本当前只复制 NanaZip-License.md、Mile.Mobility-License.md、NOTICE.md
```

`MYGOZIP_INSTALL_RESOURCES=1 sh native/scripts/build-macos.sh` 会把 `bin/` 与 `licenses/` 复制到 `resources/darwin-arm64/`；这只是旧的手动通路。app 构建用：

```sh
CGO_ENABLED=0 go tool mygo build -skip-dmg -skip-installer -o tmp/<out>
```

产物在 `tmp/<out>/darwin-arm64/MyGoZip.app`。**当前手动流程的缺陷**是：mygo 构建先在无 worker/模块时完成 app 签名，之后再把 `bin/` 等拷入，导致 `codesign --verify --deep --strict` 失败（114 实证：`a sealed resource is missing or invalid`，新增了 `bin/engine-build.json`、`bin/engine-worker`、`bin/NanaZip.Core.so`）。task-116 将提供 `/native/scripts/package-native.sh` 之类的打包步骤，把资源全部放入后再做嵌套签名、清单重算与最终 app 签名；在它落地前，按 §4 的顺序操作，不能先签 app 再拷资源。

## 4. manifest SHA 重算、嵌套签名与最终 App 签名顺序

**为什么顺序重要**：ad-hoc/Developer ID 签名会改写 Mach-O，产物 SHA 会变。本任务实测（`tmp/license-bundle-source-offer/sign-probe`，2026-12-28）：

```text
codesign --force --sign - --timestamp=none engine-worker
codesign --force --sign - --timestamp=none NanaZip.Core.so
engine-worker  sha256 197409e9… → 27e999a2…   (before → after)
NanaZip.Core.so sha256 b4af1eb0… → 922dde3e…
```

而 host 启动时按 `engine-build.json` 校验 worker 与 Core 的 sha256/bytes（`internal/enginehost/worker.go:1455-1501`，`buildRoot = dirname(moduleDir) = Contents/Resources`）。所以**必须先在最终字节上签名，再计算清单哈希**；若先写清单再签名，host 会拒绝。正确顺序：

1. **构建**：按 §3 得到未签名的 worker/模块与清单。
2. **嵌套签名**（在最终放置位置或构建输出目录均可，关键是之后不再改这些字节）：

   ```sh
   codesign --force --sign - --timestamp=none <bin>/engine-worker
   codesign --force --sign - --timestamp=none <bin>/NanaZip.Core.so
   codesign --force --sign - --timestamp=none <bin>/NanaZip.ZS.Codecs.so
   codesign --force --sign - --timestamp=none <bin>/NanaZip.Codecs.so
   ```

   `engine-probe` 不随 app 分发，不必签；若将来随包，需同样处理。ad-hoc 下 `--timestamp=none`；正式 Developer ID 签名/公证由 operator 另行替换为正式凭据流程。

3. **重算 runtime manifest**：对已签名的最终文件重跑构包脚本的清单步骤（`write-build-manifest.mjs`）：`artifacts[].sha256/bytes`、`multiModuleHash` 必须对应签名后的字节；`modules.*.sourceTreeSha256` 与源码树、`patches` 与 `manifest_source.json` 不变。可直接用：

   ```sh
   node native/scripts/write-build-manifest.mjs \
     --native native \
     --work <work> \
     --out <dir-containing-signed-bin> \
     --caps <work>/capabilities.json \
     [--hasher-report <hasher-report.json>] [--format-report <format-report.json>]
   ```

   `<dir-containing-signed-bin>` 可以是构建输出目录（之后整体拷入 app），也可以是 app 的 `Contents/Resources`（若在原位签名；此时 `engine-build.json` 写到 `Contents/Resources/bin/engine-build.json`，`licenses/` 复制到 `Contents/Resources/licenses/`）。清单步骤只应使用打包脚本实际使用的同一组报告/能力参数；不要在重算后再次修改 `bin/` 下任何文件。清单中的 `licenses.nanazip`（`7d2fafc6…`）与 `licenses.mileMobility`（`64fe7c76…`）必须与随包文本字节一致。

4. **放入全部资源**：把签好的 `bin/engine-worker`、`NanaZip.Core.so`、`NanaZip.ZS.Codecs.so`、`NanaZip.Codecs.so`、`engine-build.json`，以及 `licenses/`（`collect-license-bundle.mjs bundle` 产物 + 构建的 `NOTICE.md`）、`LICENSE`、`THIRD_PARTY_NOTICES.md`、`SOURCE_INSTRUCTIONS.md`、`license-bundle.json`（以及已组装并校验的源码包，若该版本随包）放进 app。**这一步之后不得再改/加/删资源**；若改了必须重新从第 2 步开始（重新嵌套签名 → 重算清单 → 重签 app）。
5. **最终 App 签名**（最后一步）：

   ```sh
   codesign --force --sign - --timestamp=none --identifier com.mygozip.app <path>/MyGoZip.app
   codesign --verify --deep --strict --verbose=2 <path>/MyGoZip.app
   codesign -dv <path>/MyGoZip.app
   ```

   `codesign -dv` 应显示 `Identifier=com.mygozip.app`、`Signature=adhoc`、`TeamIdentifier=not set`、`flags=0x2(adhoc)`。ad-hoc 开发包不是正式签名/公证，`spctl` 拒绝属预期；不要用 `spctl --disable`、不要移除 quarantine、不要买证书或冒充正式发布。
6. **校验**：

   ```sh
   # 清单与最终文件：从 app 的 Resources 计算 worker/Core sha256/bytes 对照 engine-build.json
   shasum -a 256 <app>/Contents/Resources/bin/engine-worker <app>/Contents/Resources/bin/NanaZip.Core.so
   # 许可 bundle 校验（先在临时目录生成再拷入，或直接校验 app 中 licenses 目录副本）
   node native/scripts/collect-license-bundle.mjs verify-bundle <bundle-dir>
   ```

若 `codesign --verify` 报 `a sealed resource is missing or invalid`，说明签名后又改了资源；回到第 2 步。

## 5. 替换/重建场景（按 LGPL 相关部分区分）

**A. 只替换动态 `NanaZip.Core.so`（改 7-Zip Core 部分）**

1. 需要可用的 prepared NanaZip 源码树与 `native/Makefile`。只重建 Core 目标：

   ```sh
   sh native/scripts/fetch-sources.sh
   make -f native/Makefile OUT=<out>/darwin-arm64 <out>/darwin-arm64/bin/NanaZip.Core.so
   ```

   依赖 `NanaZip.Core.vcxproj` 的 275 个源文件 + `MyWindows.cpp` + 36 个 Codecs 库文件 + shim。若改动了 `native/patches/*.patch`，必须同步 `native/worker/manifest_source.json` 的 `patches` 列表与哈希（worker 内嵌该清单，host 要求两边相等），并重建 worker；若只做等 ABI 的内部修改、不动 patch 列表，worker 内嵌来源元数据不变。
2. Core 是独立共享库（`otool -L` 仅系统库），由 worker 按文件名 `dlopen`；替换 Core 可替换这一部分，但**不能替换 worker 里静态链接的 68 个 `SevenZip` 文件**。
3. 对新的 `NanaZip.Core.so` 做嵌套签名 → 重算 `engine-build.json`（worker 哈希不变、Core 哈希/bytes 更新，`multiModuleHash` 随之更新）→ 放入 app → 重签 app → 验证。host 会因 Core 哈希不匹配而拒绝未更新清单的替换。

**B. 替换静态 worker 前端（68 个 `SevenZip` 文件 + shim/C ABI + Go worker）**

- 这就是“静态链接 LGPL 前端”的部分：仅换 `.so` 不够，必须从源码重建 worker。
- 改源码/补丁后，先按 §3 重建 `libNanaZipEngine.a` 与 `engine-worker`；`build-macos.sh` 会把 `libNanaZipEngine.a` 的 sha 作为 `-X main.engineLibHash=…` 编进 worker。若手工构建，务必保留该 ldflag，否则 worker 自检/握手不一致。
- 若修改了 `native/patches`，同步 `native/worker/manifest_source.json` 并重建 worker（内嵌的 tag/commit/patch 元数据与 host 清单校验相关）。改上游源码但不改 patch 记录时，`engine-build.json` 仍显示原 tag/commit/patches；清单没有签名，不是源真实性的证明——该限制应如实告知接收者。
- 之后同样：嵌套签名 worker（及 Core 若也重编）→ 重算清单 → 放资源 → 重签 app。

**C. 替换 `NanaZip.ZS.Codecs.so` / `NanaZip.Codecs.so`**

- `make -f native/Makefile OUT=<out> <out>/bin/NanaZip.ZS.Codecs.so` 或 `native/codecs-port/scripts/build-codecs-port.sh`（后者输出/覆盖规则见其脚本；生产注册须保持 15/30 与 82/36/47 能力，或由打包/清单步骤同步能力）。
- host 对 worker/Core 强制哈希校验；对 ZS/Codecs 不强制哈希，但 live capabilities 必须等于清单 `capabilities`；新增/删除能力必须重算清单并同步 `manifest_source.json` 的注册表。模块存在与否影响加载；文件放错或缺失会改变能力。
- 替换后同样：嵌套签名 → 重算清单 → 放资源 → 重签 app。

**D. 完整重打包**：见 §6 与 §7；从干净 `git archive` 构建，资源全部入包后再签名，不能签后 copy。

## 6. 完整对应源码计划（task-116 组装，task-117 验证；本文件不声称已随包）

对应源码（corresponding source）应当让接收者能重建并重新链接/替换上述 LGPL 相关部分（动态 Core/ZS/Codecs、静态 worker 前端）。以下为工程计划与可执行验证步骤，**当前仓库/本 app 尚未包含该源码包**；由 task-116 构建并纳入包，由 task-117 独立检查。本文件不作出三年书面要约，不把“仓库 URL”当作源码提供方式。

### 6.1 计划组成

1. **Root 项目源码**：`git archive <release-commit>`（干净提交，非 dirty 工作树），包含 `main.go`、`internal/**`、`native/**`（`engine/`、`shim/`、`patches/`、`worker/`、`scripts/`、`Makefile`、`codecs-port/`）、`docs/legal/`、`native/licenses/`、构建/打包脚本、`go.mod`/`go.sum`、`bun.lock`/`package.json`（构建元数据；JS 脚手架不在运行时）。
2. **固定 NanaZip 源码**：NanaZip tag `7.0.1935.0`、tag object `5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b`、commit `b41904d1c7d5ea8401af91b107f8f6c9411d3df5` 的完整树，应用 `native/patches/0001`、`0002` 后的 prepared 树（放置于 `tmp/native-engine-worker/src`，保留 `.mygozip-prepared`：`commit=b419…; mile=e4f1…; patches=5cf93de7…`）。`fetch-sources.sh` 在 marker/vcxproj/Mile 头都存在时为 no-op，因此随包带 prepared 树可在无网络时重建；也可改为带上游 archive+patches 并允许首次 fetch，但不能只给链接。
3. **补丁/shim/C ABI**：`native/patches/*.patch`、`native/shim/`、`native/engine/`（在 root archive 内），以及 `native/codecs-port/overlay/` 下的 7 个 overlay 补丁（`NanaZip.Codecs.patch` + `Ufs/Romfs/WebAssembly/ElectronAsar/Zfs/Pri.patch`，由 task-100 提交）。
4. **CodecsPort**：`native/codecs-port/` 全部源码（`include/`、`src/`、`overlay/`、`scripts/`、`tests/`、`third_party/mile-json/`）；由 task-100 提交后进入 root archive。
5. **NuGet 相关源码**：Mile.Json 1.0.1057（`Mile.Json.h/cpp`、`Mile.Json.Implementation/json.hpp`、`License.md`、`Mile.Json.nuspec`；已在 `native/codecs-port/third_party/mile-json/`，nupkg SHA-256 `65102331b4dd23ac11ad47921fc535f93ee670013b06634e10662e14c3035d44`）；Mile.Windows.Helpers 1.0.1485（nupkg `6f9cb81a34346ff2d05394c4f67455adac0acd75aaf8d6852a3162a9a7160dd3` 或解包源码 + `License.md`；当前仓库只含派生头 `native/codecs-port/include/Mile.Helpers.CppBase.h` 与 NanaZip 内的 Mile helper 副本，完整对应源码需带 NuGet 包/解包内容）。
6. **Go 构建输入（重建/重链 worker 需要）**：Go `go1.27.3` 工具链；模块源码/缓存 `golang.org/x/sys v0.50.0`、`golang.org/x/text v0.43.0`（worker+app）、`github.com/egoist/mygo v1.0.0-beta.17`、`github.com/ebitengine/purego v0.11.1`、`github.com/go-text/typesetting v0.3.5`（app）以及 `go tool mygo` 所需模块。离线可重建应包含模块缓存/`vendor/` 或说明使用 `go mod download` 的网络前提；只做 BSD 许可通知不要求这些源码，但 LGPL 静态 worker 的重新链接需要 worker 侧 Go 源码与工具链。
7. **许可与说明**：本 bundle（`LICENSE`、`THIRD_PARTY_NOTICES.md`、`licenses/`、`SOURCE_INSTRUCTIONS.md`、`license-bundle.json`）以及构建生成的 `licenses/NOTICE.md`（task-100 owner 的 `native/manifest/NOTICE.md` 经 `write-build-manifest.mjs` 复制；与本 bundle 分开，116 必须一并放进 app 与源码包）。
8. **打包元数据**：`source-manifest.json`/收据（各 archive 与文件 SHA-256、release commit、构建/验证命令与结果）；116 的 `build-receipt`。不得包含用户数据、证书、私钥或本机绝对路径。

### 6.2 组装与验证步骤（116 执行；当前仅记录）

1. 从干净 release commit 取 root archive：`git archive --format=tar.gz -o <pkg>/mygozip-root-<commit>.tar.gz <release-commit>`；记录 SHA-256。
2. 取/生成 prepared NanaZip 树（可 `sh native/scripts/fetch-sources.sh` 后打包，或从已固定的本地/镜像源取；源树 commit/patches/marker 必须与 `manifest.json` 的 pins 一致）；记录树哈希/源文件哈希。
3. 打入 `tmp/native-engine-worker/deps/Mile.Mobility`（commit `e4f1c2eb…`，含 `License.md` 与 `.mygozip-prepared`）。
4. 打入 Mile.Windows.Helpers 1.0.1485 的 NuGet 包/解包源码与 `License.md`（SHA 见 §6.1），以及已验证的 Mile.Json 源码（已在 root archive）。
5. 打入 Go 模块缓存/工具链（若随包）或明确列出获取方式与版本；记录 SHA。
6. 组装 `corresponding-source.tar` 或分卷，并做 SHA-256 列表；不依赖远程仓库可达性。
7. **离线重建验证**：解包到干净临时目录，不引用共享工作区/环境变量/用户数据；跑 `sh native/scripts/build-macos.sh`（或打包脚本的源码重建子命令）；验证 worker/Core/ZS/Codecs 产出、能力、真实读写/哈希 smoke、许可文本存在。构建非逐字节可复现（base 与 ZS 构建的 worker/Core 哈希不同），所以验证以功能/行为、清单重算、签名通过为准，不要求旧哈希相等。
8. **替换/重链 smoke**（验证源码确实可用）：在临时副本中改一处可观察的源码/构建参数后重建，按 §4 重算清单并重签，确认 app 启动/能力与改动一致；不修改用户文件。
9. **源包清单**：把源码包 SHA、文件列表、重建结果、`license-bundle.json` SHA、`engine-build.json` SHA、app 最终 SHA 写入 build receipt；task-117 独立复核。

### 6.3 许可义务的工程对应（非法律结论）

- 7-Zip/LGPL 部分：动态 `NanaZip.Core.so`、`NanaZip.ZS.Codecs.so`、`NanaZip.Codecs.so` 已作为独立共享库加载；worker 静态链接的 68 个 `SevenZip` 文件通过源码 + 重建步骤提供重新链接路径；对应源码包计划包含 root/NanaZip/patches/shim/CodecsPort/NuGet/Go 构建输入。
- 是否满足 LGPL 2.1 §6(a)（完整对应源码 + 可重链对象/源码）、§6(b)（共享库机制）、§6(c)（书面要约，若采用）等，以及静态前端是否构成 derivative、unRAR 声明/文档是否足够、Apache/BSD/MIT 通知是否充分，均由法务/operator 判断。本文件只给出工程事实与可执行步骤，不下合规结论。
- 清单/哈希校验不是签名：`engine-build.json` 本身未签名（由 app 签名封住）；替换者可以重算清单并重签，这是替换机制的一部分，也意味着清单哈希不能单独证明来源。正式发布仍需 Developer ID/公证/Windows 签名等 operator 门。

## 7. 验证清单（task-116/117 可复跑）

- [ ] 从干净 `git archive` 构建，不用 dirty 工作树；app/worker `go version -m` 的 vcs revision 对应 release commit、`modified=false`（或如打包过程修改工作树，需在 receipt 说明）。
- [ ] 资源全部入 app 后再嵌套签名/清单重算/最终 app 签名；`codesign --verify --deep --strict` 通过；无签后 copy。
- [ ] `engine-build.json` 的 worker/Core sha256/bytes 与最终 app 内文件一致；能力等于 82/36/47（或该版本实际值）；licenses.nanazip/mileMobility 哈希与随包文本一致；`licenses/NOTICE.md` 来自该次构建。
- [ ] `node native/scripts/collect-license-bundle.mjs bundle --out <tmp>` 与 `verify-bundle` 通过；bundle 内无本机用户主目录、home 路径或绝对本地路径；源码校验覆盖 `nanazip`、`mileDeps`、`goroot`、`gomodcache`、repo 文本；NuGet 证据在存在时校验（不存在则记录）。
- [ ] app 内包含 `LICENSE`、`THIRD_PARTY_NOTICES.md`、`SOURCE_INSTRUCTIONS.md`、`licenses/` 全部文本、`license-bundle.json`、`licenses/NOTICE.md`；`THIRD_PARTY_NOTICES.md` 含 unRAR 声明与各组件通知。
- [ ] 对应源码包存在、SHA 已入 receipt、可离线重建（或明确网络前提），重建产物能按 §4 完成替换与重签；不改用户数据。
- [ ] 不宣称正式签名/公证/合规；operator 法务/发布门仍保留。

## 8. 限制与未决（不冒充已解决）

- 法务定性：LGPL §6 各项、静态 worker 前端、清单哈希/重签对“可替换”的影响、unRAR 限制、Apache/BSD/MIT 通知充分性、BLAKE3/go-text 双许可选择与商业/闭源分发，均需法务/operator 审核。
- 114 的 release 候选是旧 dirty `1d6f880` 且签名失效；重建干净或修签名不代表法务认可或正式发布。
- 第三方来源：Kanzi/GmSSL/RHash/FreeBSD/LZ4/xxHash/LZ5 无独立版本 pin；Brotli/Zstd/BLAKE3/nlohmann 的文本来自版本匹配的上游 tag 而非 vendored 文件（vendored 树无 LICENSE）；Lizard FSE/HUF 的 BSD-3 条件借自 Zstd v1.6.0 LICENSE（无 Lizard LICENSE），保留原 Yann Collet/Facebook 版权；RHash 上游 COPYING 与 vendored 头不一致；NuGet 包无 git commit pin、NuGet 签名未验证。
- Windows 真实构建/运行/签名、安装器、MSIX 再分发未涉及；app 当前为 ad-hoc 开发包，不是正式分发。
- 本文件不作出三年书面要约；不默认网络发布；不买证书；不修改用户文件。对应源码是否随包由 116 实施、117 验证。

## 9. 本任务证据（2026-12-28）

- `tmp/license-bundle-source-offer/sign-probe/`：嵌套 ad-hoc 签名的 before/after SHA 探针（证明签名改变哈希，支撑 §4 顺序）。
- `tmp/license-bundle-source-offer/fetched/`：版本匹配的上游许可文本（Brotli v1.2.1、BLAKE3 1.8.7、Zstd v1.6.0、LGPL-2.1、Apache-2.0、nlohmann v3.12.0）的抓取记录与 SHA。
- `tmp/license-bundle-source-offer/make-license-inputs.mjs`、`compiled-groups.json`：从实际固定源码与编译清单生成文本/清单的脚本与中间计数（临时工具，不随产品）。
- 实际校验与 bundle 产物见 `tmp/license-bundle-source-offer/verify/`（`check`、`selftest`、`bundle`、`verify-bundle` 输出与完整 SHA），由 `node native/scripts/collect-license-bundle.mjs` 生成；票 69 记录结果。