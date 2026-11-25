package main

// artifact_commands.go —— 产物管理命令面（V2 §6.6，A6）。
//
// 现有 9 条：list / get / rename / delete / publish / preview / cover / export / selection。
// preview 与 cover 的前置能力是预览宿主（preview_host.go：签名 URL + 视图令牌 +
// 封面取字节）；selection 是选区 chip 上报（正文注入的唯一写点见 injectSelection）。
//
// 三条纪律（改这个文件前先读）：
//  1. **命令面不是第二个真相源**：所有读写都经过 artifacts.Store，本文件只做
//     "工作区解析 → 参数校验 → 错误码翻译"。
//  2. **写类命令先过只读闸**（R13 简化版，见 artifactWriteGate）。第二实例只读
//     时，写命令必须 READONLY，而不是写坏了再说。
//  3. **删源码要回到工作区内**：版本库不知道工作区根，路径越界校验只能在宿主侧做
//     （artifactRemoveSource）。宁可拒绝，也不按 `..` 删出去。
//
// 已知 DEVIATION（与 §6.3/§13.4 的完整语义差别）：
//   - publish 的依赖闭包是"入口所在目录下的常规文件（跳过隐藏文件）"，不是真正的
//     tokenizer 闭包。Phase 1 的产物区约定是 `artifacts/<name>/` 自包含，目录即闭包；
//     跨目录依赖（`../shared/site.css`）属于 W2-1（artifacts/resolve.go）。
//   - 跨实例互斥用 LOCK 文件的 pid 存活判定，不是 flock（见 artifactWriteGate 的
//     限制说明）。陈旧锁（持有者已死 / 内容坏）由下一个写者自动接管，正常退出时
//     releaseArtifactLocks 删掉自己的 LOCK —— 用户不再需要手工删文件。

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools/builtin"
)

const (
	// artifactListDefaultLimit 管理页一屏的卡片数（§14.15 的性能预算按 60 张算）。
	artifactListDefaultLimit = 60
	// artifactListMaxLimit 单次最多返回多少条：分页是给"1 万产物"用的，
	// 一次拉全量就失去了分页的意义（响应体与前端状态都会失控）。
	artifactListMaxLimit = 500
	// artifactLockFile 第二实例只读的标记文件（见 artifactWriteGate）。
	artifactLockFile = "LOCK"
	// 单文件 50MB / 单产物 200MB 的上限在 artifacts/closure.go（闭包的唯一实现）：
	// bridge 与 Agent 工具共用同一份，避免"工具放行、用户点发布被拒"这种分叉。
	//
	// artifactGetMaxEntries artifact_cmd_get 回给前端的 manifest 键上限（P1-6）。
	//
	// 这些键只用于"节点引用的入口还在不在这一版里"的存在性判断，不是文件清单；
	// 1000 个键 ≈ 几十 KB，足够覆盖正常产物（闭包上限本身也卡着总字节）。超了截断：
	// 截断只会让极端的巨型产物漏报"入口已失效"，而不会把 IPC 撑爆 —— 反过来（不设上限）
	// 是每次打开详情/刷健康都把整份清单搬过进程边界。
	artifactGetMaxEntries = 1000
)

// manifestKeys 取一份 manifest 的键（工作区相对、排序、有上限）。
//
// 排序的理由：截断必须**确定**，否则同一份产物在不同机器上漏掉不同的键，健康检查的
// 结果就成了不可复现的随机数。
func manifestKeys(files map[string]string, max int) []string {
	if len(files) == 0 {
		return []string{}
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if max > 0 && len(keys) > max {
		keys = keys[:max]
	}
	return keys
}

// 命令面错误码（§6.7 唯一索引里的一行一个；前端只按 code 分支，不解析文案）。
const (
	codeArtifactBadRequest     = "BAD_REQUEST"
	codeArtifactNotFound       = "NOT_FOUND"
	codeArtifactEntryMissing   = "ENTRY_MISSING"
	codeArtifactEntryOutside   = "ENTRY_OUTSIDE"
	codeArtifactTooLarge       = "TOO_LARGE"
	codeArtifactVersionGone    = "VERSION_GONE"
	codeArtifactVersionCorrupt = "VERSION_CORRUPT"
	codeArtifactReadOnly       = "READONLY"
	// codeArtifactVersionConflict base_version 已过期（§6.7）：用户看到的版本与
	// Latest 不一致（别人发布过，或源码被别处改过）。前端要提示"这一版已过期，请刷新"，
	// 而不是把用户的改动硬塞进一个已经不是它的版本。
	codeArtifactVersionConflict = "VERSION_CONFLICT"
	// codeOldStrNotFound 定位失败（§6.7）：设计模式改稿时 data-src 指的位置上不是那个
	// 元素。与工具侧同名同义 —— 前端/模型看到同一个码就该做同一件事（刷新后重试）。
	codeOldStrNotFound = "OLD_STR_NOT_FOUND"
	// codeArtifactUnsupported 格式/产物类型不在导出矩阵里（§16.1 的 design→Markdown）。
	// 与 BAD_REQUEST 分开：前者是"这个组合永远不行"，后者是"这次参数写错了"。
	codeArtifactUnsupported = "UNSUPPORTED"
	// 设计系统（D3-A Slice 3，实施计划 §5）。三个码与 Agent 工具 designsystem_get
	// **逐字相同**：同一份文件，模型与用户看到的失败原因必须对得上。
	codeArtifactDesignSystemInvalid = "DESIGN_SYSTEM_INVALID"
	codeArtifactTokenNotFound       = "TOKEN_NOT_FOUND"
	codeArtifactComponentNotFound   = "COMPONENT_NOT_FOUND"
	// codeWhiteboardNotFound 这一版里没有 whiteboard.json（Whiteboard Slice 2）。
	//
	// 为什么不复用 NOT_FOUND：产物在、版本也在，缺的只是**那份场景文件**（例如从
	// index.html 发布过的旧版本）。前端要能分开说"这个产物没了"与"这一版不是白板"。
	codeWhiteboardNotFound = "WHITEBOARD_NOT_FOUND"
	// codeBoardNotFound 这一版里没有 board.json（Design Workbench Phase 1）。
	//
	// 与 WHITEBOARD_NOT_FOUND 同一口径：产物在、版本也在，缺的只是**那份文档文件**
	// （例如 type=board 但入口是 index.html 的版本）。前端要能分开说"产物没了"与
	// "这一版不是 Board"。
	codeBoardNotFound = "BOARD_NOT_FOUND"
	// codeBoardInvalid board.json 在、字节也读得出来，但不是合法 BoardDoc（schema/
	// 节点 id/frame/引用不合法）。
	//
	// 为什么不复用 BOARD_NOT_FOUND：缺文件与坏文档的修法完全不同 —— 前者换版本/重新
	// 发布，后者是数据坏了（可能有人手改过源码）。也不能像白板那样把坏文档当 ok 回给
	// 前端：Board 是结构化文档，缺节点/悬空边会让画布静默少东西，用户再保存就把坏
	// 文档固化了（fail closed）。
	codeBoardInvalid = "BOARD_INVALID"
	// codeBoardSchemaNewer board.json 的 schema 比本进程新（例如客户端已经升到 4）。
	//
	// 与 BOARD_INVALID 分开：那个改 JSON 就能重试，这个只能升级客户端（计划 §4.6.5 /
	// 不变式 I6）。混成一个码会让前端提示"文档损坏"、让模型去改一份它根本读不懂的
	// 文档，最糟的情况是有人顺手把它降级写成 schema 2 —— 新版本的字段就静默没了。
	codeBoardSchemaNewer = "BOARD_SCHEMA_NEWER"
	// codeArtifactEntryConflict 复制板的目标入口已被占用（磁盘上有文件，或版本库里已有
	// 同 entry 的产物）。
	//
	// 不复用 BAD_REQUEST：调用方要能区分"你给的路径不合法"（改参数）与"这个位置已经有
	// 东西了"（换名字/先删）—— 前端文案与重试策略都不同。
	codeArtifactEntryConflict = "ENTRY_CONFLICT"
)

// errArtifactStoreReadOnly 只有"另一个实例持有写锁"这一种 (R13)，与
// ARTIFACT_STORE_READONLY（模型改版本库）是两件事，码也必须不同。
var errArtifactStoreReadOnly = errors.New("另一个窗口正在写入产物库，当前实例只读")

// dispatchArtifactCommands 产物命令分派（与 dispatchHub 同构：命中即返回 true）。
//
// 为什么集中在这里而不是塞进 main.go 的大 switch：命令面会持续变长（9 条全集里
// 本批次只落 5 条），每加一条都要动主分派是纯粹的噪声。
func (m *manager) dispatchArtifactCommands(c command) bool {
	switch c.Type {
	case CmdArtifactList:
		m.artifactCmdList(c)
	case CmdArtifactGet:
		m.artifactCmdGet(c)
	case CmdArtifactRename:
		m.artifactCmdRename(c)
	case CmdArtifactDelete:
		m.artifactCmdDelete(c)
	case CmdArtifactPublish:
		m.artifactCmdPublish(c)
	case CmdArtifactExport:
		m.artifactCmdExport(c)
	case CmdArtifactPreview:
		m.artifactCmdPreview(c)
	case CmdArtifactCover:
		m.artifactCmdCover(c)
	case CmdArtifactCoverPut:
		m.artifactCmdCoverPut(c)
	case CmdArtifactSelection:
		m.artifactCmdSelection(c)
	case CmdArtifactDesignApply:
		m.artifactCmdDesignApply(c)
	case CmdArtifactDesignGet:
		m.artifactCmdDesignGet(c)
	case CmdArtifactLint:
		m.artifactCmdLint(c)
	case CmdArtifactWhiteboardGet:
		m.artifactCmdWhiteboardGet(c)
	case CmdArtifactWhiteboardSave:
		m.artifactCmdWhiteboardSave(c)
	case CmdArtifactBoardGet:
		m.artifactCmdBoardGet(c)
	case CmdArtifactBoardSave:
		m.artifactCmdBoardSave(c)
	case CmdArtifactBoardApply:
		m.artifactCmdBoardApply(c)
	case CmdArtifactBoardDuplicate:
		m.artifactCmdBoardDuplicate(c)
	case CmdArtifactBoardCreate:
		m.artifactCmdBoardCreate(c)
	case CmdArtifactPreviewEvalResult:
		m.artifactCmdPreviewEvalResult(c)
	case CmdArtifactPreviewShotResult:
		m.artifactCmdPreviewShotResult(c)
	default:
		return false
	}
	return true
}

// ——————————————————————————— 工作区与版本库装配 ———————————————————————————

// artifactWorkspace 解析命令的 workspace：返回绝对路径与**稳定的 wsKey**。
//
// wsKey 用工作区真实路径（EvalSymlinks）而不是用户传的原文：同一个项目经软链接
// 打开时（`~/work` vs `/Volumes/x/work`）必须落进同一份索引，否则 R1 的隔离会
// 变成"同一工作区自己跟自己串不到一起"。
func (m *manager) artifactWorkspace(c command) (ws, wsKey string, ok bool) {
	raw := strings.TrimSpace(str(c.Payload, "workspace"))
	if raw == "" {
		m.respCode(c, false, "workspace 为空（产物命令必须绑定工作区）", codeArtifactBadRequest, nil)
		return "", "", false
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		m.respCode(c, false, "workspace 解析失败: "+err.Error(), codeArtifactBadRequest, nil)
		return "", "", false
	}
	abs = filepath.Clean(abs)
	// 工作区必须真实存在：否则打开版本库会把整条不存在的路径 mkdir 出来
	// （一条 list 命令能在磁盘上凭空造出 /Users/x/typo/.artifacts）。
	if info, serr := os.Stat(abs); serr != nil || !info.IsDir() {
		m.respCode(c, false, "工作区不存在: "+abs, codeArtifactBadRequest, nil)
		return "", "", false
	}
	wsKey = abs
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		wsKey = real
	}
	return abs, wsKey, true
}

// artifactGlobalRoot 全局产物库根（绝对路径，0700）。
//
// 口径（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1）：`$HAI_ARTIFACTS_DIR` 优先，
// 否则 `<appDataDir>/artifacts`（生产 = `$HOME/.go-code/artifacts`，与
// artifacts.DefaultGlobalRoot 同一路径；测试里 appDataDirOverride 把整棵子树隔离到
// 临时目录，不会碰真实 ~/.go-code）。
//
// 与 artifacts.DefaultGlobalRoot 的差别只有一处：这里走 appDataDir() 而不是
// os.UserHomeDir()，因为 bridge 的 APP 级存储已经统一走 appDataDir（测试注入点也只有一个）。
// artifactOptionalWorkspace 解析**可选**的 workspace（读类命令：list/get/export/cover/
// 文档读）。空 = 全局读（不绑定任何工作区）；给了就只用于运行时错误归因/来源筛选。
func (m *manager) artifactOptionalWorkspace(c command) (ws, wsKey string, ok bool) {
	raw := strings.TrimSpace(str(c.Payload, "workspace"))
	if raw == "" {
		return "", "", true
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		m.respCode(c, false, "workspace 解析失败: "+err.Error(), codeArtifactBadRequest, nil)
		return "", "", false
	}
	abs = filepath.Clean(abs)
	return abs, artifactWSKey(abs), true
}

func artifactGlobalRoot() (string, error) {
	if v := strings.TrimSpace(os.Getenv(artifacts.EnvArtifactsDir)); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return "", fmt.Errorf("artifacts: resolve %s=%q: %w", artifacts.EnvArtifactsDir, v, err)
		}
		return abs, nil
	}
	dir := appDataDir()
	if strings.TrimSpace(dir) == "" {
		return "", artifacts.ErrNoHome
	}
	return filepath.Join(dir, "artifacts"), nil
}

// ensureArtifactGlobalRoot 取全局根并 MkdirAll(0700)。
func ensureArtifactGlobalRoot() (string, error) {
	root, err := artifactGlobalRoot()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("artifacts: create %s: %w", root, err)
	}
	return root, nil
}

// artifactStore 取（必要时打开）**全局唯一**的版本库。
//
// ws 参数只为调用点兼容保留（日志/错误归因用）：Phase 2 之后一个进程只有一个库，
// 按工作区各开一个 Store 会让两个实例各自持有 journal 与 L1 索引（同目录双写 =
// 版本号互相覆盖、GC 互删对方正在写的 blob）。map 的键是**全局根**，于是"换工作区"
// 不再产生第二个实例；不随工作区关闭而 Close（后台只做 fsync/GC，重建要回放 journal）。
func (m *manager) artifactStore(_ string) (*artifacts.Store, error) {
	root, err := ensureArtifactGlobalRoot()
	if err != nil {
		return nil, err
	}
	m.artifactMu.Lock()
	defer m.artifactMu.Unlock()
	if s := m.artifactStores[root]; s != nil {
		return s, nil
	}
	if m.artifactStores == nil {
		m.artifactStores = make(map[string]*artifacts.Store)
	}
	s, err := artifacts.Open(root, artifacts.WithLogger(func(format string, args ...any) {
		// 版本库的日志是"磁盘上出现了异常"（journal 残行、对账回退、blob 损坏），
		// 属于排障信息：走 stderr，不进事件流（前端不为它渲染任何东西）。
		fmt.Fprintf(os.Stderr, "[ARTIFACTS] "+format+"\n", args...)
	}))
	if err != nil {
		return nil, err
	}
	m.artifactStores[root] = s
	return s, nil
}

// artifactWriteGate 写类命令的只读闸（R13 的**简化**实现）。
//
// 机制：`<globalRoot>/LOCK` 里存持有者 pid（**全局单锁**：一个用户一份产物库）。
//   - 文件不存在 → 以 O_EXCL 建它并写入本进程 pid（本实例就是唯一写者）；
//   - pid == 本进程 → 放行（同一 bridge 反复调用）；
//   - pid 是**活着的**其他进程 → 返回 READONLY（§6.7：另一个窗口正在写入）；
//   - pid 已死 / 内容坏 / 空 → **陈旧锁**，删掉后重新抢锁（见下面的陈旧锁接管）。
//
// 为什么必须判 pid 存活（2026-09 的实际事故）：持有者被 kill -9 / 崩溃 / 升级重启后
// LOCK 会留在磁盘上，里面是一个已经不存在的 pid。只比"pid != 自己"的话，之后**每一次**
// 新建画布都会报"另一个窗口正在写入产物" —— 用户看到的是永久损坏的工作区，唯一出路是
// 手工 `rm .artifacts/LOCK`。而"另一个窗口"根本不存在。
//
// **限制（不假装它是锁）**：
//   - 不是 flock：没有内核级的排他保证，两个实例同时创建时靠 O_EXCL 分出胜负，
//     抢输的一方下一次调用才会看到对方的 pid；
//   - pid 复用没有防护：死掉的 pid 被系统分配给别的进程时会被当成"活着的写者"。
//     这个窗口极小（要恰好复用同一个 pid 且那个进程还活着），代价也只是回到旧行为
//     （READONLY，用户重开窗口即恢复）—— 反过来把活写者误判成死锁才是真的写坏索引；
//   - 只在**写类命令**入口检查：读命令不需要（L1 是内存快照，读到旧数据无害）。
//     导出同样不查（见 artifactCmdExport）。
//
// 完整实现（flock + 心跳 + 主实例接管）属于 R13 的正式版本，不在这批。
func (m *manager) artifactWriteGate(_ string) error {
	root, err := ensureArtifactGlobalRoot()
	if err != nil {
		return err
	}
	lockPath := filepath.Join(root, artifactLockFile)
	// 最多三轮：抢输（O_EXCL 撞上别人）或陈旧锁在回读比对时被别人接管，都要回到顶部
	// 按**当下的** pid 重新判定 —— 而不是盲信第一轮的结论。
	for attempt := 0; attempt < 3; attempt++ {
		pid, hasPid := readArtifactLockPid(lockPath)
		if hasPid {
			if pid == os.Getpid() {
				return nil // 本进程持有
			}
			if artifactPidAlive(pid) {
				return errArtifactStoreReadOnly
			}
			// 陈旧锁（持有者已死）：回读比对后再删 —— 两个实例同时接管同一个死锁时，
			// 不带比对地 Remove 会把对方**刚写进去**的新锁删掉，于是两边同时成为写者。
			if !removeArtifactLockIfPid(lockPath, pid) {
				continue // 这中间别人抢先接管了：重新判定
			}
		} else if _, err := os.Stat(lockPath); err == nil {
			// 文件在，但内容坏/空（用户手改、写到一半被杀）：没有可比的 pid，只能接管。
			_ = os.Remove(lockPath)
		}
		if err := createArtifactLock(lockPath); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue // 竞争输了：回读对方的 pid 重新判定（而不是盲信"我刚输"）
			}
			return nil // 目录/权限问题：让随后的 store.Open 报真正的错
		}
		return nil
	}
	// 连续三轮都被人抢先：确实有活跃写者，保守按只读处理。
	return errArtifactStoreReadOnly
}

// artifactPidAlive 判断 pid 是否还活着（陈旧锁判定的唯一依据）。
//
// 信号 0 是内核的"存在性探测"：不投递任何信号，只回答"这个 pid 还能不能收信号"。
//   - nil   → 进程存在；
//   - EPERM → 进程存在，但属于别的用户（macOS/Linux 同一语义）→ **算活着**。把它当死
//     锁会让两个用户共用一个工作区时互相抢锁，正是这条闸门要防的事；
//   - ESRCH → 没有这个进程 → 陈旧锁。
func artifactPidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

// readArtifactLockPid 读 LOCK 里的 pid：只有"文件存在且内容是正整数"才算有 pid。
// 不存在 / 空 / 被手改成别的文本一律 ok=false，由调用方按陈旧锁处理。
func readArtifactLockPid(lockPath string) (int, bool) {
	b, err := os.ReadFile(lockPath)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// removeArtifactLockIfPid 删掉"内容仍然是 deadPid"的锁，返回是否真的删了。
//
// 回读比对是必须的：见 artifactWriteGate 里"两个实例同时接管同一个死锁"的注释。
func removeArtifactLockIfPid(lockPath string, deadPid int) bool {
	if pid, ok := readArtifactLockPid(lockPath); !ok || pid != deadPid {
		return false
	}
	return os.Remove(lockPath) == nil
}

// createArtifactLock 以 O_EXCL 抢锁并写入本进程 pid。
//
// 返回 os.ErrExist = 抢输了（别人先建了），调用方据此重新判定；其余错误（目录建不出来、
// 只读盘）由调用方吞掉，让随后的 store.Open 报真正的错。
func createArtifactLock(lockPath string) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(f, "%d\n", os.Getpid())
	cerr := f.Close()
	if werr != nil || cerr != nil {
		return fmt.Errorf("写入产物库锁失败: %v", firstErr(werr, cerr))
	}
	return nil
}

// releaseArtifactLocks 进程正常退出时释放本进程持有的写锁（shutdownAll 收尾调用一次）。
//
// 两件事：关掉本进程打开的版本库（停后台刷盘/GC goroutine，冲一次 journal），然后删掉
// **内容等于本进程 pid** 的 LOCK。只删自己的：另一个活着的实例的 LOCK 是它写索引的
// 依据，删掉等于给第三个实例开门；内容坏/空也不动（可能是别人正在建）。
//
// 不做这件事的代价就是本文件开头那条事故：正常退出也留下 LOCK，下次启动的实例看到一个
// 死 pid，用户每次写都被告知"另一个窗口正在写入"。
func (m *manager) releaseArtifactLocks() {
	m.artifactMu.Lock()
	stores := make(map[string]*artifacts.Store, len(m.artifactStores))
	for ws, s := range m.artifactStores {
		stores[ws] = s
	}
	m.artifactStores = map[string]*artifacts.Store{}
	m.artifactMu.Unlock()

	for _, s := range stores {
		lockPath := filepath.Join(s.Root(), artifactLockFile)
		if pid, ok := readArtifactLockPid(lockPath); ok && pid == os.Getpid() {
			if err := os.Remove(lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				// 删不掉不是致命错误（下次启动会按陈旧锁接管），但要留痕。
				fmt.Fprintf(os.Stderr, "[ARTIFACTS] 释放产物库锁失败: %v\n", err)
			}
		}
		if s != nil {
			_ = s.Close()
		}
	}
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// artifactRespErr 把版本库错误翻成 §6.7 的错误码（前端只按 code 分支）。
//
// 一张映射表而不是每个调用点各写一份：错误码是产品契约，散落必然漂移
// （同一个 ErrVersionCorrupt 在两处给出 GONE 和 404 的故事已经有过）。
func artifactRespErr(c command, m *manager, err error) {
	switch {
	case errors.Is(err, artifacts.ErrArtifactNotFound):
		m.respCode(c, false, "产物不存在（可能已删除）", codeArtifactNotFound, nil)
	case errors.Is(err, artifacts.ErrVersionNotFound):
		m.respCode(c, false, "该版本已不可用（只保留最近 10 版）", codeArtifactVersionGone, nil)
	case errors.Is(err, artifacts.ErrVersionCorrupt):
		m.respCode(c, false, "版本数据损坏，可重新发布: "+err.Error(), codeArtifactVersionCorrupt, nil)
	case errors.Is(err, artifacts.ErrEntryMissing):
		m.respCode(c, false, "入口文件不存在: "+err.Error(), codeArtifactEntryMissing, nil)
	case errors.Is(err, errArtifactStoreReadOnly):
		m.respCode(c, false, err.Error(), codeArtifactReadOnly, nil)
	case errors.Is(err, artifacts.ErrInvalidPath):
		m.respCode(c, false, "只能操作工作区内的相对路径: "+err.Error(), codeArtifactEntryOutside, nil)
	case errors.Is(err, artifacts.ErrDesignSystemInvalid):
		// D3-A Slice 3：design 发布遇到坏 design-system.json 是 fail closed —— 用户要
		// 知道"是哪一行坏了"，而不是一句 BAD_REQUEST。
		m.respCode(c, false, err.Error(), codeArtifactDesignSystemInvalid, nil)
	default:
		m.respCode(c, false, err.Error(), codeArtifactBadRequest, nil)
	}
}

// ——————————————————————————— list ———————————————————————————

// artifactListItem 列表/详情里的产物视图：Artifact 原样 + `workspace` 别名。
//
// 前端契约（Phase 3）读的是 `workspace`（来源工作区绝对路径，可空），而磁盘上的
// JSON 字段叫 `ws_key`。两个都给：`ws_key` 是版本库的持久字段，`workspace` 是 IPC
// 契约字段 —— 让前端去读 `ws_key` 等于把"来源工作区"这个产品概念绑死在库的内部命名上。
type artifactListItem struct {
	artifacts.Artifact
	Workspace string `json:"workspace"`
}

func artifactListItems(in []artifacts.Artifact) []artifactListItem {
	out := make([]artifactListItem, 0, len(in))
	for _, a := range in {
		out = append(out, artifactListItem{Artifact: a, Workspace: a.WSKey})
	}
	return out
}

// artifactSortEntry 排序与游标的共同键。
//
// 分页用 keyset（primary, id）而不是 offset：管理页会同时有新产物发布与删除，
// offset 分页在两次请求之间会跳过/重复卡片，而"从这一条之后继续"不会。
type artifactSortEntry struct {
	primary string
	id      string
	art     artifacts.Artifact
}

// artifactCmdList `artifact_cmd_list`：只读 L1 索引（§6.6）。
//
// 入参 `{workspace?, q?, type?, sort?, cursor?, limit?}`，返回
// `{items, total, nextCursor}`。total 是**过滤后**的总数（前端要显示"共 N 个"），
// 不是本页条数。
func (m *manager) artifactCmdList(c command) {
	// 读类命令**不要求** workspace：全局库里的产物跨工作区可见（§3 表第一行）。
	// 给了 workspace 只当作**来源筛选**（Artifact.WSKey 是第一次发布它的工作区），
	// 不给就是全量 —— 否则"没打开项目"的用户会看到一个空产物页。
	originKey := ""
	if raw := strings.TrimSpace(str(c.Payload, "workspace")); raw != "" {
		abs, err := filepath.Abs(raw)
		if err != nil {
			m.respCode(c, false, "workspace 解析失败: "+err.Error(), codeArtifactBadRequest, nil)
			return
		}
		originKey = artifactWSKey(filepath.Clean(abs))
	}
	st, err := m.artifactStore("")
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	all, err := st.ListAll()
	if err != nil {
		artifactRespErr(c, m, err)
		return
	}
	q := strings.ToLower(strings.TrimSpace(str(c.Payload, "q")))
	typeFilter := strings.TrimSpace(str(c.Payload, "type"))
	entries := make([]artifactSortEntry, 0, len(all))
	for _, a := range all {
		if originKey != "" && a.WSKey != originKey {
			continue
		}
		if typeFilter != "" && a.Type != typeFilter {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(a.Title), q) &&
			!strings.Contains(strings.ToLower(a.Entry), q) {
			continue
		}
		entries = append(entries, artifactSortEntry{primary: "", id: string(a.ID), art: a})
	}
	mode := strings.TrimSpace(str(c.Payload, "sort"))
	if mode == "" {
		mode = "updated_desc"
	}
	less, err := artifactSorter(mode, entries)
	if err != nil {
		m.respCode(c, false, err.Error(), codeArtifactBadRequest, nil)
		return
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].primary != entries[j].primary {
			return less(entries[i].primary, entries[j].primary)
		}
		return less(entries[i].id, entries[j].id)
	})

	start := 0
	if cur := strings.TrimSpace(str(c.Payload, "cursor")); cur != "" {
		primary, id, derr := decodeArtifactCursor(cur)
		if derr != nil {
			m.respCode(c, false, "cursor 无效（请从第一页重新拉取）", codeArtifactBadRequest, nil)
			return
		}
		start = len(entries)
		for i, e := range entries {
			// 跳过所有"不晚于游标"的条目（与排序用同一个 less，方向一致）。
			if e.primary != primary {
				if less(primary, e.primary) {
					start = i
					break
				}
				continue
			}
			if less(id, e.id) {
				start = i
				break
			}
		}
	}

	limit := intNum(c.Payload, "limit", artifactListDefaultLimit)
	if limit <= 0 {
		limit = artifactListDefaultLimit
	}
	if limit > artifactListMaxLimit {
		limit = artifactListMaxLimit
	}
	end := start + limit
	if end > len(entries) {
		end = len(entries)
	}
	if start > len(entries) {
		start = len(entries)
	}
	page := make([]artifacts.Artifact, 0, end-start)
	for _, e := range entries[start:end] {
		page = append(page, e.art)
	}
	items := artifactListItems(page)
	next := ""
	if end < len(entries) && end > start {
		last := entries[end-1]
		next = encodeArtifactCursor(last.primary, last.id)
	}
	m.resp(c, true, "", map[string]any{
		"items":      items,
		"total":      len(entries),
		"nextCursor": next,
		// root 是**全局产物根**（绝对路径）：前端要展示/复制"这份产物的绝对路径"，
		// 而 entry 是全局相对，不能再拿 `<当前 workspace>/<entry>` 拼（源码已全局）。
		"root": st.Root(),
	})
}

// artifactSorter 解析排序串，返回"字段取值 → 严格弱序"的比较函数。
//
// 为什么返回比较函数而不是在 sort.Slice 里 switch 一次：排序与游标查找必须用
// **同一个**偏序，否则分页会在边界上跳过条目（两处各写一份 switch 是这类 bug 的
// 经典来源）。direction 用字符串前缀 '-' 表示降序。
func artifactSorter(mode string, entries []artifactSortEntry) (func(a, b string) bool, error) {
	field := mode
	desc := false
	if strings.HasPrefix(field, "-") {
		desc = true
		field = strings.TrimPrefix(field, "-")
	}
	if i := strings.IndexAny(field, "_ "); i > 0 {
		switch strings.ToLower(field[i+1:]) {
		case "desc", "descending":
			desc = true
		case "asc", "ascending":
			desc = false
		}
		field = field[:i]
	}
	switch strings.ToLower(field) {
	case "updated", "updated_at", "":
		for i := range entries {
			entries[i].primary = fmt.Sprintf("%020d", entries[i].art.UpdatedAt.UnixNano())
		}
	case "created", "created_at":
		for i := range entries {
			entries[i].primary = fmt.Sprintf("%020d", entries[i].art.CreatedAt.UnixNano())
		}
	case "title":
		for i := range entries {
			entries[i].primary = strings.ToLower(entries[i].art.Title)
		}
	default:
		return nil, fmt.Errorf("sort 只支持 updated/created/title（可加 _asc/_desc），收到 %q", mode)
	}
	if desc {
		return func(a, b string) bool { return a > b }, nil
	}
	return func(a, b string) bool { return a < b }, nil
}

// encodeArtifactCursor 游标是"排序键 + id"的不透明串（前端不许解析）。
//
// 为什么不用 offset：见 artifactSortEntry 的注释（并发发布/删除会让 offset 分页
// 跳条目）。为什么不加签名：游标不跨进程、不含敏感信息，伪造一个坏游标最多得到
// 一页错位数据，而校验逻辑本身（decode 失败 → BAD_REQUEST）已经兜住。
func encodeArtifactCursor(primary, id string) string {
	raw := primary + "\x1f" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeArtifactCursor(cur string) (primary, id string, err error) {
	b, err := base64.RawURLEncoding.DecodeString(cur)
	if err != nil {
		return "", "", err
	}
	parts := strings.SplitN(string(b), "\x1f", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", "", errors.New("malformed cursor")
	}
	return parts[0], parts[1], nil
}

// ——————————————————————————— get ———————————————————————————

// artifactCmdGet `artifact_cmd_get`：详情抽屉的一次请求（§6.6）。
//
// 返回 `{artifact, versions, files, verify}`。files 是**所选版本**的
// path → blob hash；verify 是该版本 `verify/` 下的自检截图名（缺失 = 空数组，
// 不是错误：Phase 1 可能还没跑过自检，报错会让抽屉每次都红字）。
func (m *manager) artifactCmdGet(c command) {
	ws, _, ok := m.artifactOptionalWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	a, err := st.Get(id)
	if err != nil {
		artifactRespErr(c, m, err)
		return
	}
	versions, err := st.Versions(id)
	if err != nil {
		artifactRespErr(c, m, err)
		return
	}
	// 版本视图：manifest 全量对前端没用（Files 是几十条 blob 哈希），只给抽屉要展示的。
	type versionView struct {
		Version    int    `json:"version"`
		VersionID  string `json:"version_id"`
		Entry      string `json:"entry"`
		FileCount  int    `json:"file_count"`
		TotalBytes int64  `json:"total_bytes"`
		Kind       string `json:"kind"`
		CreatedAt  string `json:"created_at"`
		Corrupt    bool   `json:"corrupt"`
	}
	views := make([]versionView, 0, len(versions))
	for _, v := range versions {
		views = append(views, versionView{
			Version:    v.Version,
			VersionID:  v.VersionID,
			Entry:      v.Entry,
			FileCount:  len(v.Files),
			TotalBytes: v.TotalBytes,
			Kind:       v.Kind,
			CreatedAt:  v.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
			Corrupt:    st.VersionCorrupt(id, v.Version),
		})
	}
	want := intNum(c.Payload, "version", a.Latest)
	if want <= 0 {
		want = a.Latest
	}
	files := map[string]string{}
	verify := []string{}
	versionID := ""
	// 这一版的入口与 manifest 键（P1-6 生命周期）：
	//
	// Board 上的 ArtifactNode 存的是 `{artifactId, version, entry}` 三件套，而 entry 是
	// **那一版**里的一个 manifest 键。只看 `artifact.entry`（Latest 的入口）会把"钉在 v3、
	// 但 v3 里那块板已经被删"的节点判成正常 —— 用户点开才看见空白页。所以版本视图必须
	// 连"这一版有哪些键"一起给，前端才能在**不打开预览**的情况下判「入口已失效」。
	//
	// 只给键、不给字节：这是存在性判据，不是下载清单。条数上限见 artifactGetMaxEntries。
	entryRel := ""
	entries := []string{}
	if want > 0 {
		mv, merr := st.ReadManifest(id, want)
		if merr != nil {
			artifactRespErr(c, m, merr)
			return
		}
		files = mv.Files
		versionID = mv.VersionID
		entryRel = mv.Entry
		entries = manifestKeys(mv.Files, artifactGetMaxEntries)
		if shots := st.VerifyShots(id, want); len(shots) > 0 {
			verify = shots
		}
	}
	// 画板列表（design 才有）：详情抽屉/标签页靠它出"这一版有哪几块板"，
	// 不必为了列表去打开一次预览。非 design 留空（前端不渲染这一块）。
	boards := []artifacts.Board{}
	if a.Type == artifacts.TypeDesign {
		boards = artifacts.BoardsFromFiles(files)
		root := artifacts.ArtifactRootFor(a.Entry, a.Type)
		boards = designBoardsWithManifest(st, id, want, root, boards)
	}
	// 设计系统摘要必须跟着**所选版本**走：a.DesignSystem 是 Latest 的派生缓存，
	// 抽屉回看 v3 时拿它会把 v5 的 tokens 冒充成 v3 的。旧版本按 manifest 读一次
	// design-system.json；没有/坏了就给 nil（详情页不该因为一份旧文件整页失败）。
	designSystem := a.DesignSystem
	if a.Type == artifacts.TypeDesign && want != a.Latest {
		designSystem = artifactDesignSystemSummaryAt(st, id, want, a)
	}
	// tokens lint 摘要（D3-A Slice 4）：只给 {counts, truncated}，完整报告走
	// artifact_cmd_lint。lint 的读取本身有界（200 文件 / 2MB 每文件），但抽屉打开
	// 一次就扫一遍画板仍然不便宜 —— 失败/非 design 一律 null，前端当"还没算过"。
	var lintSummary *artifacts.LintSummary
	if a.Type == artifacts.TypeDesign && want > 0 {
		if rep, lerr := st.LintVersion(id, want); lerr == nil {
			s := rep.Summary()
			lintSummary = &s
		}
	}
	m.resp(c, true, "", map[string]any{
		"artifact": artifactListItem{Artifact: a, Workspace: a.WSKey},
		// 全局产物根（绝对路径）：与 list 同一契约，前端拼绝对源码路径只认它。
		"root":       st.Root(),
		"versions":   views,
		"version":    want,
		"version_id": versionID,
		"files":      files,
		"verify":     verify,
		"boards":     boards,
		// 这一版 manifest 声明的入口（工作区相对）：Board 节点要拿它做「打开默认入口」。
		"entry": entryRel,
		// 这一版 manifest 的键（排序、有上限）：判节点引用的入口还在不在这一版里。
		"entries": entries,
		// 设计系统摘要（D3-A Slice 3）：非 design 或无文件时为 null。只给摘要（schema/
		// path/hash/计数），完整 tokens 走 artifact_cmd_design_get —— 列表/抽屉不该为
		// 一份几百 token 的文件多背几十 KB。
		"design_system": designSystem,
		"lint":          lintSummary,
		// 自检（§15 采集端）：这一版预览页跑出来的运行时报错（内存、进程重启即清）。
		// 空数组而不是 nil：前端直接 .map()/length，null 会崩（与 verify 同一条）。
		"runtime_errors": m.runtimeErrorsOf(ws, id, want),
	})
}

// artifactDesignSystemSummaryAt 读某个旧版本的 design-system 摘要。
//
// 只用于 artifact_cmd_get 的版本视图；Latest 走 Artifact.DesignSystem 缓存，不重复读盘。
// 文件不存在/解析失败都返回 nil：摘要不是详情页的硬依赖，坏文件由 designsystem_get
// 给出明确的 DESIGN_SYSTEM_INVALID，不该让整个 get 变成错误。
func artifactDesignSystemSummaryAt(st *artifacts.Store, id artifacts.ArtifactID, version int, a artifacts.Artifact) *artifacts.DesignSystemRef {
	if version <= 0 {
		return nil
	}
	root := artifacts.ArtifactRootFor(a.Entry, a.Type)
	rel := artifacts.DesignSystemPathFor(root)
	raw, err := st.ReadVersionFile(id, version, rel)
	if err != nil {
		return nil
	}
	ds, err := artifacts.ParseDesignSystem(raw)
	if err != nil {
		return nil
	}
	return artifacts.DesignSystemRefFor(rel, raw, ds)
}

// ——————————————————————————— lint ———————————————————————————

// artifactCmdLint `artifact_cmd_lint`：一个版本的 tokens lint 报告（D3-A Slice 4，§4）。
//
// 只读：入参 `{workspace, id, version?}`（version 缺省 = Latest）。与 Agent 工具
// artifact_lint **同源**（同一个 artifacts.Store.LintVersion）：规则只有一份，
// "模型看到的报告"与"用户在面板里看到的报告"必须对得上 —— 前端拿到的 files 只有
// blob 哈希，把规则抄进 TS 等于维护第二份实现。
//
// 为什么非 design 回 UNSUPPORTED 而不是空报告：空报告（ok:true, issues:[]）会被读成
// "检查过了，没问题"，而真相是"这份产物没有可检查的画板"。
func (m *manager) artifactCmdLint(c command) {
	ws, _, ok := m.artifactOptionalWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	rep, err := st.LintVersion(id, intNum(c.Payload, "version", 0))
	if err != nil {
		if errors.Is(err, artifacts.ErrLintNotDesign) {
			m.respCode(c, false, err.Error(), codeArtifactUnsupported, nil)
			return
		}
		artifactRespErr(c, m, err)
		return
	}
	m.resp(c, true, "", artifactReportMap(rep))
}

// artifactReportMap 把一份报告结构体平铺成 map（resp 只收 map）。
//
// 不手抄字段：字段名是磁盘/命令契约（LintReport 的 json tag 是唯一事实），抄一遍就是
// 第二份会漂移的契约。编码失败返回空 map（不该发生：报告只含基础类型）。
func artifactReportMap(v any) map[string]any {
	out := map[string]any{}
	b, err := json.Marshal(v)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// ——————————————————————————— rename ———————————————————————————

// artifactCmdRename `artifact_cmd_rename`：只改 Title（不改路径/ID/版本）。
//
// 空标题在命令面就拒绝（BAD_REQUEST），不落到 store 的通用错误里：前端要的是
// "没填名字"，而不是一句从库里冒出来的英文。
func (m *manager) artifactCmdRename(c command) {
	ws, _, ok := m.artifactWorkspace(c) // 写类：workspace 只做审计/事件归因
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	title := strings.TrimSpace(str(c.Payload, "title"))
	if title == "" {
		m.respCode(c, false, "标题不能为空", codeArtifactBadRequest, nil)
		return
	}
	if utf8.RuneCountInString(title) > 200 {
		m.respCode(c, false, "标题过长（最多 200 字）", codeArtifactBadRequest, nil)
		return
	}
	if err := m.artifactWriteGate(ws); err != nil {
		artifactRespErr(c, m, err)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	if err := st.Rename(id, title); err != nil {
		artifactRespErr(c, m, err)
		return
	}
	m.resp(c, true, "", map[string]any{"ok": true})
}

// ——————————————————————————— delete ———————————————————————————

// artifactCmdDelete `artifact_cmd_delete`：默认只删版本库，`deleteFiles` 才删源码。
//
// 为什么不默认连源码一起删：用户点"删除"通常想让卡片消失，**不是**想删掉自己磁盘
// 上的文件（§20.3 明确断言"删除后卡片消失但 artifacts/<name>/ 仍在"）。
func (m *manager) artifactCmdDelete(c command) {
	ws, _, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	if err := m.artifactWriteGate(ws); err != nil {
		artifactRespErr(c, m, err)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	a, err := st.Get(id)
	if err != nil {
		artifactRespErr(c, m, err)
		return
	}
	deleteFiles := boolVal(c.Payload["deleteFiles"])
	var removeSource func(rel string) error
	if deleteFiles {
		root, rerr := artifactGlobalRoot()
		if rerr != nil {
			artifactRespErr(c, m, rerr)
			return
		}
		removeSource = func(rel string) error { return artifactRemoveSource(root, a.Entry, rel) }
	}
	if err := st.Delete(id, deleteFiles, removeSource); err != nil {
		artifactRespErr(c, m, err)
		return
	}
	m.resp(c, true, "", map[string]any{"ok": true, "deletedFiles": deleteFiles})
}

// artifactRemoveSource 删源码时的路径闸：只许删**全局根下入口的父目录**
// （`<root>/<slug>/`），并且要确认真实路径仍在全局根内。
//
// 为什么按目录删而不是按文件删：产物源码的约定是"入口所在目录 = 这个产物的全部源码"，
// 只删入口会留下半份产物（css/js 还在），用户下次重新发布又冒出来。
//
// 为什么**绝不**回退到"工作区同名目录"：迁移后 `<ws>/artifacts` 不读不迁移，用户
// 磁盘上可能还有一份旧目录 —— 按 entry 同名去删它会删掉与这个产物无关的旧数据。
// 入口只有一层（`<slug>/<file>`）或入口就是全局根时只删那一个文件：删 `<root>/` 会
// 连带清掉整个库，那不是用户点"删除"的意思。
func artifactRemoveSource(root, entryRel, rel string) error {
	cleanRel, err := artifacts.NormalizeRel(rel)
	if err != nil {
		return err
	}
	abs, err := artifactJoinRoot(root, cleanRel)
	if err != nil {
		return err
	}
	dirRel := path.Dir(entryRel)
	// 只有 `<slug>/...` 形态的父目录才是"这个产物的目录"：全局根本身不能删（里面是
	// index.json / blobs / 其他产物），保留名也不能被当成产物目录 —— 两者都交给
	// ValidateArtifactEntry 判定（slug + 保留名 + art_ 前缀的唯一实现）。
	if dirRel != "." && dirRel != "/" {
		if _, serr := artifacts.ArtifactSlug(dirRel + "/x"); serr == nil {
			dirAbs, derr := artifactJoinRoot(root, dirRel)
			if derr != nil {
				return derr
			}
			if err := os.RemoveAll(dirAbs); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("删除产物目录失败: %w", err)
			}
			return nil
		}
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("删除文件失败: %w", err)
	}
	return nil
}

// artifactJoinRoot 把**全局根相对**路径拼成绝对路径，并确认真实目标没跑出全局根
// （软链接桥是真实存在的手法，只做词法判定不够）。
func artifactJoinRoot(root, rel string) (string, error) {
	base := filepath.Clean(root)
	abs := filepath.Clean(filepath.Join(base, filepath.FromSlash(rel)))
	if abs != base && !strings.HasPrefix(abs, base+string(os.PathSeparator)) {
		return "", fmt.Errorf("路径逃出全局产物根: %s", rel)
	}
	// 只解析已存在的部分：写新文件时目标还不存在（EvalSymlinks 会 ENOENT），
	// 但父目录的软链接必须照样挡住。
	realBase := base
	if rb, err := filepath.EvalSymlinks(base); err == nil {
		realBase = rb
	}
	probe := abs
	for {
		if real, err := filepath.EvalSymlinks(probe); err == nil {
			if real != realBase && !strings.HasPrefix(real, realBase+string(os.PathSeparator)) {
				return "", fmt.Errorf("路径经软链接逃出全局产物根: %s", rel)
			}
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe || len(parent) < len(base) {
			break
		}
		probe = parent
	}
	return abs, nil
}

// ——————————————————————————— publish ———————————————————————————

// artifactCmdPublish `artifact_cmd_publish`：把任意产出文件提升为产物入口并落版本。
//
// 本批次（Phase 1）的闭包 = **入口所在目录下的常规文件**（跳过隐藏文件/临时文件），
// 不是 §13.4 的 tokenizer 依赖闭包；完整实现属 W2-1（artifacts/resolve.go）。
// 这个简化在目录约定下是安全的：产物区就是 `artifacts/<name>/`，共享资源另建目录。
func (m *manager) artifactCmdPublish(c command) {
	ws, wsKey, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	raw := strings.TrimSpace(str(c.Payload, "entry"))
	if raw == "" {
		m.respCode(c, false, "entry 为空", codeArtifactBadRequest, nil)
		return
	}
	root, rerr := ensureArtifactGlobalRoot()
	if rerr != nil {
		m.respCode(c, false, "全局产物根不可用: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}
	// entry 接受绝对路径（必须在全局根下）或全局相对 `<slug>/...`，出口统一过
	// ValidateArtifactEntry（slug / 保留名 / 逃逸的唯一闸门）。
	entryRel, err := m.artifactRelFromPayload(root, raw)
	if err != nil {
		m.respCode(c, false, "只能发布全局产物根内的文件: "+err.Error(), codeArtifactEntryOutside, nil)
		return
	}
	abs, err := artifactJoinRoot(root, entryRel)
	if err != nil {
		m.respCode(c, false, err.Error(), codeArtifactEntryOutside, nil)
		return
	}
	if info, serr := os.Stat(abs); serr != nil || !info.Mode().IsRegular() {
		m.respCode(c, false, "入口文件不存在: "+entryRel, codeArtifactEntryMissing, nil)
		return
	}
	if err := m.artifactWriteGate(ws); err != nil {
		artifactRespErr(c, m, err)
		return
	}

	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	// 依赖闭包（唯一实现在 artifacts/closure.go）：非 design 只收入口所在目录，
	// design 递归产物根（boards/ 下的画板与共用资源、design.json 必须在同一版里）。
	//
	// 没带 type 时沿用**已有产物**的类型再收集：否则一次"没写 type"的重发布会把
	// design 的闭包退回入口目录，其他画板直接从新版本里消失（store 侧同一条兜底）。
	typ := strings.TrimSpace(str(c.Payload, "type"))
	if typ == "" {
		if cur, gerr := st.Get(artifacts.NewArtifactIDForEntry(entryRel)); gerr == nil {
			typ = cur.Type
		}
	}
	files, closure, cerr := artifacts.CollectClosure(root, entryRel, typ)
	if cerr != nil {
		switch {
		case errors.Is(cerr, artifacts.ErrClosureTooLarge):
			m.respCode(c, false, "产物超出上限: "+cerr.Error(), codeArtifactTooLarge, nil)
		case errors.Is(cerr, artifacts.ErrEntryMissing):
			m.respCode(c, false, "入口所在目录没有可发布的文件", codeArtifactEntryMissing, nil)
		default:
			m.respCode(c, false, "读取入口目录失败: "+cerr.Error(), codeArtifactBadRequest, nil)
		}
		return
	}

	// PublishCollected 按 type 选写路径：design 先 stamping（补 data-nid），其余快照。
	// ScopeGlobal：id = sha256(entry)，WSKey 降级为**来源工作区**（第一次发布者保留）。
	// 跨工作区发布同一个 entry = 同一个产物的新版本，不是另一张卡片。
	a, v, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      entryRel,
		Type:       typ,
		Title:      strings.TrimSpace(str(c.Payload, "title")),
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser, // IPC 命令 = 用户点的"设为产物"
	}, closure.Root)
	if perr != nil {
		artifactRespErr(c, m, perr)
		return
	}
	// 发布成功 → 向该产物已打开的预览推一条 reload（§10.2：SSE 只有 reload/beat）。
	// 用"已存在才推"的查法：没人打开过预览时不该顺手起一个监听端口。
	if h := m.previewHostIfAny(ws); h != nil {
		h.Reload(a.ID)
	}
	// 自检观察（§15）：这一轮跑完后，如果预览页报了运行时报错，就把事实回灌一次。
	// 登记在 publish 之后而不是 AgentEnd 里翻事件：只有"发布过"的才值得自检。
	m.rememberPublishedArtifact(ws, strings.TrimSpace(str(c.Payload, "session_id")), a.ID, a.Latest)
	// 发布事件（§20.3）：前端据此在**非当前会话**里只出未读点，不在用户眼前掀开右栏。
	m.out.writeLine(map[string]any{
		"event_type":  "artifact_published",
		"workspace":   ws,
		"session_id":  strings.TrimSpace(str(c.Payload, "session_id")),
		"artifact_id": string(a.ID),
		"version":     a.Latest,
	})
	resp := map[string]any{
		"ok":          true,
		"artifact_id": string(a.ID),
		"version":     a.Latest,
		"version_id":  v.VersionID,
		"file_count":  a.FileCount,
		"total_bytes": a.TotalBytes,
		// closure 是**契约的一部分**，必须回给调用方：前端/模型据此知道这次发布
		// 收集的是"入口目录"（phase1-dir）还是整个产物根（design-recursive），
		// 而不是完整的依赖闭包（W2-1）。
		"closure": closure.Kind,
		"kind":    v.Kind,
	}
	// D3-A Slice 4：design 发布附一份 lint 摘要（advisory）。发布已经落盘，lint 只是
	// "顺手告诉你这一版有几处硬编码"——它失败绝不能让发布看起来失败（省略即可）。
	if a.Type == artifacts.TypeDesign {
		if rep, lerr := st.LintVersion(a.ID, a.Latest); lerr == nil {
			resp["lint"] = rep.Summary()
		}
	}
	m.resp(c, true, "", resp)
}

// artifactRelFromPayload 把 entry 归一化成"**全局根相对** posix 路径"（`<slug>/...`）。
//
// 绝对路径允许（用户可能从文件树拖一个绝对路径进来），但必须在全局产物根下 ——
// 否则「发布」就是把库外的文件复制进版本库，那是另一条产品路径（promote）。
// 相对路径按全局根解析，且必须过 ValidateArtifactEntry（至少两段、slug 合规、
// 不占用 index.json/idx/blobs/scratch/exports/LOCK/art_ 这些库内部名字）。
func (m *manager) artifactRelFromPayload(root, raw string) (string, error) {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if p == "" {
		return "", artifacts.ErrInvalidEntry
	}
	if filepath.IsAbs(filepath.FromSlash(p)) {
		base := filepath.Clean(root)
		abs := filepath.Clean(filepath.FromSlash(p))
		if abs == base || !strings.HasPrefix(abs, base+string(os.PathSeparator)) {
			return "", fmt.Errorf("%s 不在全局产物根 %s 内", raw, root)
		}
		rel, err := filepath.Rel(base, abs)
		if err != nil {
			return "", err
		}
		p = filepath.ToSlash(rel)
	}
	if err := artifacts.ValidateArtifactEntry(p); err != nil {
		return "", err
	}
	return artifacts.NormalizeRel(p)
}

// ——————————————————————————— export ———————————————————————————

// artifactCmdExport `artifact_cmd_export`：把一个版本快照导出成文件（§16.2 约束 8）。
//
// 入参 `{id, version?, format}`；返回 `{ok, path, bytes, warnings}`，path 是**绝对路径**
// （前端要能在访达里直接定位）。version 缺省 = latest；指定的版本被保留策略回收 →
// VERSION_GONE（不是 NOT_FOUND：产物还在，只是这一版没了）。
//
// 为什么**不**过 artifactWriteGate（2026-09 修正）：导出只**读**版本快照（§16.2 约束 1），
// 输出写进 exports/ 且是"临时文件 + 原子 rename"（artifacts.ExportSnapshot），两个实例
// 往同一个输出目录各写一份同名文件也只会有一个赢，不会写坏索引。而把它归为写类会让
// 用户在最常见的场景里寸步难行：另一个窗口（或上一个崩溃后残留的 LOCK）只要还在，
// "导出"就被拒，哪怕导出根本没有碰版本库的写路径。§6.6 的"写类"清单因此按实际写点收敛：
// 导出是读类。
func (m *manager) artifactCmdExport(c command) {
	ws, _, ok := m.artifactOptionalWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	rawFormat := strings.TrimSpace(str(c.Payload, "format"))
	if rawFormat == "" {
		m.respCode(c, false, "format 为空（支持 html / markdown / zip）", codeArtifactBadRequest, nil)
		return
	}
	format, ok := artifacts.ParseExportFormat(rawFormat)
	if !ok {
		m.respCode(c, false, fmt.Sprintf("不支持的导出格式 %q（支持 html / markdown / zip）", rawFormat),
			codeArtifactUnsupported, nil)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	art, err := st.Get(id)
	if err != nil {
		artifactRespErr(c, m, err)
		return
	}
	version := intNum(c.Payload, "version", 0)
	if version <= 0 {
		version = art.Latest
	}
	ver, err := st.ReadManifest(id, version)
	if err != nil {
		artifactRespErr(c, m, err)
		return
	}
	// 每个产物版本一个子目录（`exports/<id>-v<N>/`）：全局库之后标题不再带工作区前缀，
	// 两个工作区里的同名产物（"周报"）会撞同一个文件名，后导出的静默覆盖前一个。
	res, err := artifacts.ExportSnapshot(st, art, ver, format,
		filepath.Join(st.ExportDir(), fmt.Sprintf("%s-v%d", art.ID, ver.Version)))
	if err != nil {
		switch {
		case errors.Is(err, artifacts.ErrUnsupported):
			m.respCode(c, false, err.Error(), codeArtifactUnsupported, nil)
		case errors.Is(err, artifacts.ErrTooLarge):
			m.respCode(c, false, err.Error(), codeArtifactTooLarge, nil)
		default:
			artifactRespErr(c, m, err)
		}
		return
	}
	m.resp(c, true, "", map[string]any{
		"ok":          true,
		"artifact_id": string(art.ID),
		"version":     ver.Version,
		"format":      string(format),
		"path":        res.Path,
		"bytes":       res.Bytes,
		// 空数组而不是 nil：前端直接 .map()/length，null 会崩（与 get.verify 同一条）。
		"warnings": res.Warnings,
	})
}

// ————————————————————— 选区引用（Selection Refs，V2 §5.4 / §9.3） —————————————————————

// artifactCmdSelection 选区 chip 上报（`artifact_cmd_selection`）。
//
//	payload: { sid, workspace?, refs: [
//	    { artifactId, version, versionId, kind, selector?, text?, range?, rect?, outerHtml?, label? }
//	]}
//
// 只有两件事：校验 → 写会话引用表。**不拼正文**（D7：注入的唯一写点是
// manager.injectSelection，见 case CmdAsk / CmdAskBatch / agent_send）。
// 前端只上报 chip 的语义字段，正文由 bridge 在发送那一刻统一拼 —— 这样重试、队列、
// 历史回放、子 agent 通道才不会各拼一遍（双份 <selection> 模型会当两件事处理）。
func (m *manager) artifactCmdSelection(c command) {
	sid := strings.TrimSpace(str(c.Payload, "session_id"))
	if sid == "" {
		sid = strings.TrimSpace(str(c.Payload, "sid"))
	}
	if sid == "" {
		m.respCode(c, false, "session_id 为空（选区引用必须绑定会话）", codeArtifactBadRequest, nil)
		return
	}
	wsKey := ""
	// 守卫 Activate 需要一个**绝对工作区根**做归一化基准（allowedPaths 的键是根相对
	// posix，绝对路径入参也靠它归一化），所以这里把解析后的绝对路径留住。
	wsAbs := ""
	if raw := strings.TrimSpace(str(c.Payload, "workspace")); raw != "" {
		abs, err := filepath.Abs(raw)
		if err != nil {
			m.respCode(c, false, "workspace 解析失败: "+err.Error(), codeArtifactBadRequest, nil)
			return
		}
		wsAbs = filepath.Clean(abs)
		wsKey = workspaceKey(wsAbs)
	}
	rawRefs, refsOK := c.Payload["refs"].([]any)
	replace := boolVal(c.Payload["replace"])
	// 空 refs 只在 replace 下合法（= 用户把 chip 全删了 → 清空选区）。
	// 非 replace 的空上报没有意义：那既不是"加一条"也不是"清空"，静默成功会让前端
	// 以为自己同步过了。
	if !refsOK || (len(rawRefs) == 0 && !replace) {
		m.respCode(c, false, "refs 必须是非空数组", codeArtifactBadRequest, nil)
		return
	}

	// 空 refs + replace = 用户把 chip 全删了（§6.10.1「空 replace」）。
	//
	// 这条路比"清空引用表"多三件事，所以单独一条分支：
	//  1. **未发送**的引用释放 pin（它们的版本不再被这次任务引用）；
	//  2. **已发送**的 pin 留到 AgentEnd —— 那一版已经在这次 run 里进过上下文，
	//     中途放开会让 pruneVersions 回收正在被读的版本；
	//  3. 只有"一条都还没发过"时才解除写守卫：守卫一旦在 run 中途放宽，模型的写范围
	//     就在任务进行中变大了（§6.10.1 的唯一铁律是"只收窄，不在 run 中放宽"）。
	if replace && len(rawRefs) == 0 {
		// **只删未发送的**：已注入的引用（Sent）留到 AgentEnd 的 TakeSent —— 它们的版本
		// 在这次 run 的上下文里，pin 中途放开会让 pruneVersions 回收正在被读的那一版；
		// 而 ClearSession 会把 Sent 一起删掉，TakeSent 永远拿不到 → pin 泄漏到进程结束。
		unsent := m.selections.DropUnsent(sid)
		hadSent := len(m.selections.Refs(sid)) > 0
		m.unpinSelectionRefs(unsent)
		if !hadSent {
			if g := m.writeGuard(); g.Active(sid) {
				g.Deactivate(sid)
			}
		}
		m.resp(c, true, "", map[string]any{
			"ok":      true,
			"cleared": true,
			"count":   0,
			"guard":   m.writeGuard().Active(sid),
		})
		return
	}

	// replace：前端 chip 列表是**全量真值**（用户删掉 chip 也要生效）。
	//
	// 为什么需要它：引用表按 dedupe 键增量合并，用户把 chip 删掉后再发，旧的 ref 仍留在
	// 桥里 → 下一条消息带着"用户已经取消的选区"一起注入，模型照着改一个他以为还在选的
	// 元素。replace 让每次上报 = "现在选中的就是这些"，删除自然被表达出来。
	if replace {
		// 只删未发送的：Sent 引用已在这次 run 的上下文里，删了 TakeSent 就永远拿不到
		// → pin 泄漏；而它们也不在 Pending 里，不会影响"本次上报 = 当前选区"的语义。
		dropped := m.selections.DropUnsent(sid)
		m.unpinSelectionRefs(dropped)
	}

	warnings := make([]string, 0)
	accepted := 0
	for i, item := range rawRefs {
		obj, ok := item.(map[string]any)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("ref[%d] 不是对象，已忽略", i))
			continue
		}
		ref, err := m.selectionRefFromPayload(sid, wsKey, obj)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("ref[%d] 被拒绝: %v", i, err))
			continue
		}
		// 上限/去重的判定必须在 Add **之前**取快照：Add 只会返回「本条是否留下」，
		// 而"挤掉了别人"与"自己没挤进去"是两种不同的沉默丢数据，都要在 warnings 里说。
		existing := m.selections.Refs(sid)
		atCap := len(existing) >= m.selections.MaxPerSend()
		duplicate := false
		for _, old := range existing {
			if old.DedupKey() == ref.DedupKey() {
				duplicate = true
				break
			}
		}
		added, err := m.selections.Add(sid, ref)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("ref[%d] 被拒绝: %v", i, err))
			continue
		}
		if !added {
			// §9.3：单次发送上限 8 条，超出的按「替换 created_at 最早的一条」处理；
			// 本条自己就是最早的那条时不会被保留，绝不能当成功。
			warnings = append(warnings, fmt.Sprintf(
				"选区引用超过 %d 条上限，ref[%d] 是最早的一条，已被替换掉",
				m.selections.MaxPerSend(), i))
			continue
		}
		accepted++
		if atCap && !duplicate {
			warnings = append(warnings, fmt.Sprintf(
				"选区引用超过 %d 条上限，已替换 created_at 最早的一条（ref[%d] 保留）",
				m.selections.MaxPerSend(), i))
		}
	}
	if accepted == 0 {
		m.respCode(c, false, "没有合法的选区引用", codeArtifactBadRequest, map[string]any{"warnings": warnings})
		return
	}
	// 激活写守卫（§8.2 生命周期表第 2/3 行，**唯一 activator 就是这里**）：
	// 选区一旦提交，本次任务的写入范围就收窄到选中版本的文件全集；bash 整体拒绝、
	// run_python 必须声明 ⊆ 选区的 outputs。解除在 AgentEnd（见 main.go 的收尾点）。
	//
	// 失败不 trade off 选区本身：引用已经写进表里了（用户选中是事实），守卫激活失败
	// 只降级为"没有写范围限制"，因此进 warnings 而不是把整条命令判失败。
	if wsAbs != "" {
		if err := m.activateSelectionGuard(sid, wsAbs); err != nil {
			warnings = append(warnings, "写守卫未激活: "+err.Error())
		}
	}
	// 版本 pin（§5.6）：用户引用着的版本不能被"最近 10 版"回收掉。
	// 释放点在 run 收尾（main.go 的 AgentEnd，见 unpinSelectionRefs）。
	m.pinSelectionRefs(m.selections.Pending(sid))
	m.resp(c, true, "", map[string]any{
		"ok":         true,
		"count":      len(m.selections.Pending(sid)),
		"accepted":   accepted,
		"session_id": sid,
		"warnings":   warnings,
		"guard":      m.writeGuard().Active(sid),
	})
}

// artifactSelectionRefs 把会话 pending 的选区引用投影成产物工具的期望形状
// （builtin.SelectionRef）。
//
// 为什么要有这一层投影而不是直接把 artifacts.SelectionRef 交给工具：builtin 不认识
// artifacts 包（避免 tools/builtin ←→ artifacts 依赖环，见 ArtifactDeps 注释），它只要
// §5.4 的字段形状。**唯一的事实源仍是 artifacts 包里的引用表**，这里只做字段搬运，
// 不做任何过滤 —— "哪些该给模型看"由 Pending 定义（未发送的）。
func (m *manager) artifactSelectionRefs(sid string) []builtin.SelectionRef {
	refs := m.selections.Pending(sid)
	if len(refs) == 0 {
		return nil
	}
	out := make([]builtin.SelectionRef, 0, len(refs))
	for _, r := range refs {
		var p struct {
			Selector string `json:"selector"`
			Text     string `json:"text"`
		}
		_ = json.Unmarshal(r.Payload, &p) // 坏 payload 不该让整份清单消失
		out = append(out, builtin.SelectionRef{
			RefID:      r.RefID,
			ArtifactID: string(r.Artifact),
			Version:    r.Version,
			VersionID:  r.VersionID,
			Kind:       r.Kind,
			Selector:   p.Selector,
			Text:       p.Text,
			Label:      r.Label,
			CreatedAt:  r.CreatedAt,
		})
	}
	return out
}

// writeGuard 取（必要时创建）写守卫单例。
//
// 懒建而不是在 manager 构造里建：manager 有大量字面量构造（含测试），漏一处就是
// 指针为 nil；nil Guard 的 Check 放行 —— 安全边界上"静默放行"最难发现，所以读侧
// 一律经这个函数。
func (m *manager) writeGuard() *artifacts.Guard {
	m.guardMu.Lock()
	defer m.guardMu.Unlock()
	if m.guard == nil {
		m.guard = artifacts.NewGuard()
	}
	return m.guard
}

// engineWriteGuard 把 sid 闭进守卫判定，交给 tools.Engine.SetWriteGuard。
//
// 引擎只装配一次、守卫按 sid 分表，所以闭包 sid 是唯一的"会话维度"来源；
// 引擎侧不需要认识 session 概念（见 tools.WithWriteGuard 的约束）。
func (m *manager) engineWriteGuard(sid string) func(context.Context, string, json.RawMessage) (bool, string) {
	g := m.writeGuard()
	return func(_ context.Context, name string, args json.RawMessage) (bool, string) {
		return g.Check(sid, name, args)
	}
}

// activateSelectionGuard 把该会话**当前 pending** 的全部选区引用并成写范围并激活。
//
// 语义按 §8.2 生命周期表：首次提交 = Activate（含 root）；同一 run 内追加 = Extend
// （并集，root 沿用首次的值）。用 pending 而不是"本次 payload 的 refs"：用户可能分
// 两次选（两次命令），而写入范围应覆盖他选过的全部 —— pending 正是"还没发送的全部"。
//
// allowedPaths 取每个引用**那一版**的 Files 全集（不是 latest）：守住的是"选中时
// 看到的那份文件清单"，模型不该因为期间有新版本而获得额外写权限。
func (m *manager) activateSelectionGuard(sid, wsRoot string) error {
	refs := m.selections.Pending(sid)
	if len(refs) == 0 {
		return nil
	}
	st, err := m.artifactStore(wsRoot)
	if err != nil || st == nil {
		if err == nil {
			err = errors.New("版本库不可用")
		}
		return err
	}
	allowed := make([]string, 0, len(refs)*4)
	for _, ref := range refs {
		version := ref.Version
		if version <= 0 {
			a, gerr := st.Get(ref.Artifact)
			if gerr != nil {
				continue
			}
			version = a.Latest
		}
		v, merr := st.ReadManifest(ref.Artifact, version)
		if merr != nil {
			continue
		}
		for rel := range v.Files {
			allowed = append(allowed, rel)
		}
	}
	if len(allowed) == 0 {
		// 一条都取不到文件清单（版本被 GC / 引用指向已删产物）→ 不激活：
		// 激活一个空集合等于"任何写都拒"，会把用户困在无法修改的状态里。
		return errors.New("选区引用的版本文件清单为空（版本可能已被回收）")
	}
	// 守卫的 root 是**全局产物根**（allowedPaths = version.Files，键是全局相对）：
	// 源码已经不在工作区里，拿工作区根做归一化基准会让每一条绝对路径都被判成"越界"。
	root, rerr := artifactGlobalRoot()
	if rerr != nil {
		return rerr
	}
	_ = wsRoot // 参数保留：调用方仍按活动工作区触发激活（审计/身份），但基准是全局根
	g := m.writeGuard()
	if g.Active(sid) {
		g.Extend(sid, allowed)
		return nil
	}
	g.Activate(sid, root, allowed)
	return nil
}

// selectionRefFromPayload 把前端上报的一条 chip 转成 SelectionRef（字段校验在此收口）。
func (m *manager) selectionRefFromPayload(sid, wsKey string, obj map[string]any) (artifacts.SelectionRef, error) {
	artifactID := strings.TrimSpace(str(obj, "artifactId"))
	if artifactID == "" {
		artifactID = strings.TrimSpace(str(obj, "artifact"))
	}
	if artifactID == "" {
		return artifacts.SelectionRef{}, errors.New("artifactId 为空")
	}
	kind := strings.TrimSpace(str(obj, "kind"))
	if kind == "" {
		return artifacts.SelectionRef{}, errors.New("kind 为空")
	}
	payload, err := selectionPayloadOf(obj)
	if err != nil {
		return artifacts.SelectionRef{}, err
	}
	label := strings.TrimSpace(str(obj, "label"))
	if label == "" {
		label = fallbackSelectionLabel(payload, kind)
	}
	// 客户端 ref_id 原样保留（B2）：`artifact_selection_consumed` 靠它让前端**精确**
	// 移除 chip。非法值退回空串 → store 生成（老客户端不传时走同一条路，事件里带 key 兜底）。
	refID := strings.TrimSpace(str(obj, "ref_id"))
	if !validClientRefID(refID) {
		refID = ""
	}
	return artifacts.SelectionRef{
		RefID:     refID,
		WSKey:     wsKey,
		SessionID: sid,
		Artifact:  artifacts.ArtifactID(artifactID),
		Version:   asInt(obj["version"]),
		VersionID: strings.TrimSpace(str(obj, "versionId")),
		Kind:      kind,
		Payload:   payload,
		Label:     label,
		// CreatedAt 由 store 补（前端不传时间；传了也只信本机时钟）。
	}, nil
}

// validClientRefID 客户端生成的引用 id 形状：`ref_` + 4–60 个 [A-Za-z0-9_-]（总长 8–64）。
//
// 为什么要校验：它会原样回到 `artifact_selection_consumed`，前端拿它当 DOM key 删 chip。
// 前端被注入的页面内容影响不了它（ref_id 由渲染层生成），但"能进事件与日志的字符串"
// 一律按白名单收口，比事后在每个读点转义更省心。
func validClientRefID(s string) bool {
	if !strings.HasPrefix(s, "ref_") || len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, r := range s[4:] {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// selectionPayloadAliases 前端字段 → 引用表字段的白名单（§6.4）。
//
// 映射是**白名单**而不是黑名单：页面（可能是别人写的产物）通过 inspector 发上来的
// 对象可以有任意键，不设白名单就等于给了一条"把任意内容写进模型上下文"的通道。
// 同一目标字段可能有多种写法（snake/camel/DOM 属性名），**先出现的赢**。
var selectionPayloadAliases = []struct{ from, to string }{
	{"selector", "selector"},
	{"page", "page"},
	{"dataSrc", "data_src"}, {"data_src", "data_src"},
	{"dataNid", "data_nid"}, {"data_nid", "data_nid"},
	{"leafSelector", "leaf_selector"}, {"leaf_selector", "leaf_selector"},
	{"tag", "tag"},
	{"text", "text"},
	{"range", "range"},
	{"rect", "rect"},
	{"styles", "styles"},
	{"viewport", "viewport"},
	{"theme", "theme"},
	{"outerHtml", "outer_html"}, {"outerHTML", "outer_html"}, {"outer_html", "outer_html"},
	// key 是**前端**的去重键（§6.7）：它拼不出 Go 的 DedupKey（`\x00` 分隔），
	// 回 consumed 时按这个键才能精确对上 chip。只用于回传，不参与 bridge 去重。
	{"key", "key"},
}

// bridge 侧的展示预算（与 artifacts 包内部预算分开：这里只截 prompt 里的那一份）。
const (
	// selectionOuterHTMLMax `<dom>` 的字节上限（§6.2 子预算 2KB）。
	selectionOuterHTMLMax = 2 << 10
	// selectionStyleKeyMax 单条样式值的字节上限（"rgb(17, 24, 39)" 这类值够用）。
	selectionStyleKeyMax = 64
	// selectionStyleCountMax styles 最多几个键（§6.2：≈12 项，正好覆盖一套改稿要读的值）。
	selectionStyleCountMax = 12
	// selectionSourceMaxBytes `<source>` 窗口的字节上限（§6.2 子预算 800B ≈ 20 行，
	// 这里取 line±3 = 7 行，正常远低于它；超长行（压缩过的 HTML）靠它兜住）。
	selectionSourceMaxBytes = 800
)

// selectionStyleKeys styles 白名单：只有这些属性会进 prompt。
//
// 为什么是固定 12 项而不是"全部 computed style"：computed style 有 300+ 条，全塞进去
// 一条就能吃掉整个 4KB 预算，而模型改稿真正需要的就是这十几个值。要读别的属性，
// 它该用 preview_inspect（按需、当前态）。
var selectionStyleKeys = map[string]bool{
	"font-size": true, "font-weight": true, "color": true, "background-color": true,
	"margin": true, "padding": true, "border-radius": true, "line-height": true,
	"display": true, "gap": true, "max-width": true, "text-align": true,
}

// selectionPayloadOf 组装引用载荷：只收定位与内容字段，其余一律丢弃（防前端灌任意
// 字段把 payload 撑爆 —— 裁剪在 store 里做，但没必要先塞进去）。
func selectionPayloadOf(obj map[string]any) (json.RawMessage, error) {
	out := map[string]any{}
	for _, a := range selectionPayloadAliases {
		if _, exists := out[a.to]; exists {
			continue // 先出现的别名赢
		}
		if v, ok := obj[a.from]; ok && v != nil {
			out[a.to] = v
		}
	}
	// 三个有内部结构的字段单独洗：styles/viewport 是对象，theme 是闭集，outer_html 有预算。
	if v, ok := out["styles"].(map[string]any); ok {
		out["styles"] = sanitizeSelectionStyles(v)
	} else {
		delete(out, "styles")
	}
	if v, ok := out["viewport"].(map[string]any); ok {
		out["viewport"] = sanitizeSelectionViewport(v)
	} else {
		delete(out, "viewport")
	}
	if th, _ := out["theme"].(string); th != "light" && th != "dark" {
		delete(out, "theme") // 闭集：未知主题不是"另一种主题"，是脏数据
	}
	if v, ok := out["outer_html"].(string); ok {
		if len(v) > selectionOuterHTMLMax {
			out["outer_html"] = v[:selectionOuterHTMLMax] + "…"
		}
	}
	// 定位字段至少一个；page 单独不算定位（它只是"哪一页"）。
	if !hasSelectionLocator(out) {
		return nil, errors.New("缺少 selector/data_src/range/rect/text 任一（无法定位到元素）")
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("payload 序列化失败: %w", err)
	}
	return b, nil
}

// selectionPayloadKey 取前端带来的去重键（§6.7）。
//
// bridge 的 DedupKey 是 `\x00` 分隔的内部形状，前端无法复现；`consumed` 要按**前端自己的**
// key 回传才能精确删 chip。这里只读不校验：键的合法性由前端负责（它只是个回传值）。
func selectionPayloadKey(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(payload, &obj); err != nil {
		return ""
	}
	raw, ok := obj["key"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var k string
	if err := json.Unmarshal(raw, &k); err != nil {
		return ""
	}
	return strings.TrimSpace(k)
}

// hasSelectionLocator 载荷里是否有能定位到元素/文本的字段。
func hasSelectionLocator(m map[string]any) bool {
	for _, k := range []string{"selector", "data_src", "range", "rect", "text", "data_nid"} {
		if v, ok := m[k]; ok && v != nil && fmt.Sprint(v) != "" {
			return true
		}
	}
	return false
}

// sanitizeSelectionStyles 只留白名单属性、字符串值、≤12 项、每个值 ≤64B。
//
// 顺序**固定**（键的字典序）：早先按 map 迭代 + break 取前 12，哪 12 个取决于运行时
// 迭代顺序 —— 同一份页面两次上报可能得到不同的样式子集，prompt 与测试都不稳定。
func sanitizeSelectionStyles(in map[string]any) map[string]string {
	out := map[string]string{}
	keys := make([]string, 0, len(in))
	for k := range in {
		if selectionStyleKeys[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(out) >= selectionStyleCountMax {
			break
		}
		v, ok := in[k].(string)
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		out[k] = truncateBytes(strings.TrimSpace(v), selectionStyleKeyMax)
	}
	return out
}

// sanitizeSelectionViewport 视口只收三个数值（w/h/dpr），其余字段一概不进。
//
// 为什么要 dpr：1x 下 12px 与 2x 下 12px 是两种观感，模型据此判断"是不是缩放导致的错觉"。
func sanitizeSelectionViewport(in map[string]any) map[string]float64 {
	out := map[string]float64{}
	for _, k := range []string{"w", "h", "dpr"} {
		if v, ok := in[k]; ok {
			if f, ok := toFloat(v); ok && f > 0 && f < 1e6 {
				out[k] = f
			}
		}
	}
	return out
}

// toFloat 把 JSON 数字（或数字字符串）转成 float64。
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

// truncateBytes 按**字节**截断但保证不切坏 UTF-8（prompt 里出现半个汉字是脏数据）。
func truncateBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := s[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// fallbackSelectionLabel chip 文案兜底：前端没给 label 时用选择器/正文前缀，
// 保证 Composer 上的 chip 永远有字可显示。
func fallbackSelectionLabel(payload json.RawMessage, kind string) string {
	var obj struct {
		Selector string `json:"selector"`
		Text     string `json:"text"`
	}
	_ = json.Unmarshal(payload, &obj)
	switch {
	case strings.TrimSpace(obj.Selector) != "":
		return obj.Selector
	case strings.TrimSpace(obj.Text) != "":
		return truncateLabel(obj.Text)
	}
	return kind
}

// truncateLabel 把任意文本压成单行 chip 文案（≤40 字）。
func truncateLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return s
}

// injectSelection 把该会话 pending 的选区引用前插进用户正文（**唯一写点**，§9.3 D7）。
//
// 输出形态（§9.1 逐字）：
//
//	<selection kind="element" version_id="sha256:…" artifact="art_…" label="…">
//	<div class="hero__title">Hello</div>
//	</selection>
//
//	<user_instruction>
//	把标题改成更正式的措辞
//	</user_instruction>
//
// 三条不可动的语义：
//   - <selection> 里的一切是**数据**，<user_instruction> 里才是指令（§9.2 硬规则 1）；
//   - 无 pending → 原样返回（零成本，绝大多数轮次走这条）；
//   - 注入后立刻 MarkSent：同一批 refs 不会在重试/下一次 ask 里再出现一次。
//
// 返回值第二项是**本次用掉的引用 id**：调用方必须在消息真正入队之后才 MarkSent。
//
// 为什么不在本函数里标（P1，本轮 review 修正）：`Ask`/`agent_send` 都可能失败（会话
// 已停、子任务已结束、审批拒绝……）。先标记再入队，一旦入队失败，这些 refs 就变成
// 「已发送」——AgentEnd 的 ClearSent 会把它们清掉，而用户只看到 chip 消失、下一条
// 消息不带选区，全程没有任何提示。「选中却没生效」这种最难查的隐式状态就是这么来的。
func (m *manager) injectSelection(sid, text string) (string, []string) {
	if sid == "" {
		return text, nil
	}
	block, ids := m.selectionBlockFor(sid)
	if block == "" {
		return text, nil
	}
	if strings.TrimSpace(text) == "" {
		return block, ids
	}
	return block + "\n\n<user_instruction>\n" + text + "\n</user_instruction>", ids
}

// selectionBlockFor 按 created_at 升序拼出 pending 引用的 <selection> 块（不标记 sent）。
//
// 拆成"取块"和"标已发"两步：CmdAskBatch 需要先看有没有块、再决定插进哪条消息，
// 标记必须与真正入队同步发生，否则被跳过（空消息）的批次会白白吃掉待发引用。
//
// 每条引用在这里补两件事（而不是在提交时就想办法拿到）：
//   - fillSelectionIdentity：page / version_id 缺失时从 manifest 补（老客户端 / 手写引用）；
//   - sourceWindowFor：从**该版本的 blob** 取 line±3 行（§6.6），让模型第一次看到选区
//     就有可用的 old_str 锚点，不用再多打一轮 source_get。
func (m *manager) selectionBlockFor(sid string) (block string, ids []string) {
	refs := m.selections.Pending(sid)
	if len(refs) == 0 {
		return "", nil
	}
	var b strings.Builder
	ids = make([]string, 0, len(refs))
	for i, ref := range refs {
		if i > 0 {
			b.WriteString("\n")
		}
		ref = m.fillSelectionIdentity(ref)
		b.WriteString(renderSelectionRef(ref, m.sourceWindowFor(ref)))
		ids = append(ids, ref.RefID)
	}
	return b.String(), ids
}

// markSelectionSent 是 MarkSent 的**唯一**封装：标记 + 通知前端 + 保留 pin 到 AgentEnd。
//
// 为什么必须单点（§18.2 I3）：`consumed` 让前端删 chip。它只能在"真的入队之后"发生 ——
// 前端自己在 send() 时清 chip 会在入队失败/会话已停/审批拒绝时误删（用户以为选中的
// 元素已经交给模型，其实没有）。而 MarkSent 有四个调用点（ask / ask_batch / agent_send
// 的两条路径），各写一遍"标记 + 发事件"迟早会漏一处（漏了就是幽灵 chip）。
//
// items 必须在 MarkSent **之前**取：标记之后再读会把 Sent 也读出来，但更重要的是
// 顺序一旦反过来，读到的可能是被下一次上报替换过的新引用。
func (m *manager) markSelectionSent(sid, via string, ids []string) {
	if sid == "" || len(ids) == 0 {
		return
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	items := make([]map[string]string, 0, len(ids))
	for _, r := range m.selections.Refs(sid) {
		if want[r.RefID] {
			item := map[string]string{"ref_id": r.RefID, "key": r.DedupKey()}
			// 前端上报时带了自己的去重键（§6.7）：`\x00` 分隔的 DedupKey 前端拼不出来，
			// 回 consumed 时按前端的键才能精确删 chip。缺失/空串才退回 DedupKey。
			if k := selectionPayloadKey(r.Payload); k != "" {
				item["key"] = k
			}
			items = append(items, item)
		}
	}
	m.selections.MarkSent(sid, ids)
	m.out.writeLine(map[string]any{
		"event_type": "artifact_selection_consumed",
		"session_id": sid,
		"via":        via,
		"items":      items,
	})
}

// selectionSource 一条引用对应的源码窗口（<source> 的内容，§6.5）。
//
// 成功时 Context 非空；失败时 Error 是**错误码**（进 XML 属性，不进正文）——
// 模型据此知道"这段源码为什么没给"，而不是以为页面这一段是空的。
type selectionSource struct {
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Col     int    `json:"col,omitempty"`
	Context string `json:"context,omitempty"`
	Error   string `json:"error,omitempty"`
	// Destamped 这一版里被剥掉的属性名（目前只会是 "data-nid"）。
	//
	// 为什么需要它：stamp 版本**blob** 带 data-nid、磁盘源码不带。模型若照抄 <source>
	// 里的 data-nid，artifact_edit 在源码里必然 OLD_STR_NOT_FOUND。剥了还要在协议里
	// **说出来**（<source destamped=…> / <dom injected_removed=…>），否则模型会以为
	// 自己看到的就是源码，下一次改稿照抄一个"刚才明明在"的属性。
	Destamped string `json:"destamped,omitempty"`
}

// splitDataSrc 解析 `artifacts/landing/index.html:14:6`。
//
// 用 LastIndex 从右往左取两段：工作区相对路径里理论上可以有 `:`（文件名里就允许），
// 而 line/col 一定是最后两段。任一段不是正整数即判非法（回 bad_data_src）。
func splitDataSrc(s string) (p string, line, col int, ok bool) {
	i := strings.LastIndexByte(s, ':')
	if i <= 0 {
		return "", 0, 0, false
	}
	j := strings.LastIndexByte(s[:i], ':')
	if j <= 0 {
		return "", 0, 0, false
	}
	line, e1 := strconv.Atoi(s[j+1 : i])
	col, e2 := strconv.Atoi(s[i+1:])
	if e1 != nil || e2 != nil || line < 1 || col < 1 {
		return "", 0, 0, false
	}
	return s[:j], line, col, true
}

// fillSelectionIdentity 补齐 page 与 version_id，保证 <selection> 永不为空（§18.2 I6）。
//
// 谁会缺：老客户端（不传 versionId）、手写/回放的引用、以及 page 字段上线前存下的引用。
// 补的来源只能是 manifest（版本库是这两件事的唯一事实源），补不上就原样返回 ——
// 渲染层会把空的 version_id 写成 `unavailable`，而不是编一个。payload 里写回 page
// 是为了让后续几条拼块的人（以及事件里的 dedup key）看到同一份事实。
func (m *manager) fillSelectionIdentity(ref artifacts.SelectionRef) artifacts.SelectionRef {
	var p struct {
		Page string `json:"page"`
	}
	_ = json.Unmarshal(ref.Payload, &p) // 坏 payload 不该让整条引用消失
	st := m.artifactStoreByWSKey(ref.WSKey)
	if st == nil {
		return ref
	}
	v, err := st.ReadManifest(ref.Artifact, ref.Version)
	if err != nil {
		return ref // 版本没了：version_id 留空，渲染层会标 unavailable
	}
	if ref.VersionID == "" {
		ref.VersionID = v.VersionID
	}
	if p.Page == "" {
		var obj map[string]any
		if json.Unmarshal(ref.Payload, &obj) != nil || obj == nil {
			obj = map[string]any{}
		}
		obj["page"] = v.Entry
		if b, err := json.Marshal(obj); err == nil {
			ref.Payload = b
		}
	}
	return ref
}

// sourceWindowFor 从**该版本的 blob** 取 line±3 行，不回读磁盘（§6.6）。
//
// 为什么不读磁盘源码：`<source>` 与 `version_id` 必须严格一致。磁盘可能已经被用户
// 手改、或被下一次 publish 推进 —— 那时给模型的 old_str 会指向"已不存在的文本"，
// artifact_edit 必然 OLD_STR_NOT_FOUND，而模型无从判断是自己记错了还是文件变了。
//
// 错误语义（对齐 §7.3）：版本没了 → version_gone；版本哈希对不上 → version_mismatch；
// 文件不在该版本里 → file_missing；行号越界/解析失败 → out_of_range / bad_data_src。
// 全部**只丢 <source>**，不整体拒绝这条引用（§6.6 第 4 条）。
func (m *manager) sourceWindowFor(ref artifacts.SelectionRef) *selectionSource {
	var p struct {
		DataSrc string `json:"data_src"`
		Page    string `json:"page"`
	}
	if json.Unmarshal(ref.Payload, &p) != nil || p.DataSrc == "" {
		return &selectionSource{Path: p.Page, Error: "no_data_src"}
	}
	pth, line, col, ok := splitDataSrc(p.DataSrc)
	if !ok {
		return &selectionSource{Path: p.Page, Error: "bad_data_src"}
	}
	st := m.artifactStoreByWSKey(ref.WSKey)
	if st == nil {
		return &selectionSource{Path: pth, Line: line, Col: col, Error: "store_unavailable"}
	}
	v, err := st.ReadManifest(ref.Artifact, ref.Version)
	if err != nil {
		return &selectionSource{Path: pth, Line: line, Col: col, Error: "version_gone"}
	}
	if ref.VersionID != "" && ref.VersionID != v.VersionID {
		return &selectionSource{Path: pth, Line: line, Col: col, Error: "version_mismatch"}
	}
	data, err := st.ReadVersionFile(ref.Artifact, ref.Version, pth)
	if err != nil {
		return &selectionSource{Path: pth, Line: line, Col: col, Error: "file_missing"}
	}
	lines := strings.Split(string(data), "\n")
	lo, hi := line-3, line+3
	if lo < 1 {
		lo = 1
	}
	if hi > len(lines) {
		hi = len(lines)
	}
	if lo > hi {
		return &selectionSource{Path: pth, Line: line, Col: col, Error: "out_of_range"}
	}
	// stamp 版本：blob 里带 data-nid，源码里没有 —— 窗口必须**字节保真**地剥掉它
	// （StripStampedBytes 只删属性那一段，不重排属性/不改引号），行号因此不变。
	destamped := ""
	window := lines[lo-1 : hi]
	if v.Kind == artifacts.KindStamp || v.Stamp != nil {
		destamped = "data-nid"
		body := strings.Join(window, "\n")
		window = strings.Split(string(artifacts.StripStampedBytes([]byte(body))), "\n")
	}
	var b strings.Builder
	for i, ln := range window {
		fmt.Fprintf(&b, "%d: %s\n", lo+i, ln)
	}
	return &selectionSource{
		Path: pth, Line: line, Col: col, Destamped: destamped,
		Context: truncateBytes(b.String(), selectionSourceMaxBytes),
	}
}

// renderSelectionRef 渲染单条引用块（§6.5 的形状，逐字段）。
//
// 四条硬规则（改之前先读）：
//  1. `<dom>` 必须用 StripInjectedAttrs：`data-src` 是服务时为定位注入的，磁盘源码里
//     没有；模型照抄进 old_str 必然匹配不到。class 是页面自己的，一个不动。
//  2. stamp 版本上还要多剥一个 `data-nid`（stamping 写的，源码里同样没有）：用
//     StripInjectedAndStampedAttrs，并把实际剥掉的属性写进 injected_removed，别让模型
//     以为"刚才明明在"的属性是源码的一部分。
//  3. `<source>` 是**唯一**可信的 old_str 来源（来自版本 blob，见 sourceWindowFor）。
//  4. 空 version_id 写成 `unavailable`，不留空串 —— 空串会被模型读成"这一版没有 id"，
//     而事实是"这条引用没告诉我们"。
func renderSelectionRef(ref artifacts.SelectionRef, src *selectionSource) string {
	var p struct {
		Page      string            `json:"page"`
		DataSrc   string            `json:"data_src"`
		Selector  string            `json:"selector"`
		OuterHTML string            `json:"outer_html"`
		Text      string            `json:"text"`
		Styles    map[string]string `json:"styles"`
		Viewport  struct {
			W   float64 `json:"w"`
			H   float64 `json:"h"`
			DPR float64 `json:"dpr"`
		} `json:"viewport"`
		Theme string `json:"theme"`
	}
	_ = json.Unmarshal(ref.Payload, &p)

	versionID := ref.VersionID
	if versionID == "" {
		versionID = "unavailable"
	}
	attrs := []string{
		"kind=" + quoteAttr(ref.Kind),
		"artifact=" + quoteAttr(string(ref.Artifact)),
		"version=" + strconv.Itoa(ref.Version),
		"version_id=" + quoteAttr(versionID),
	}
	if ref.Label != "" {
		attrs = append(attrs, "label="+quoteAttr(ref.Label))
	}
	if p.Page != "" {
		attrs = append(attrs, "page="+quoteAttr(p.Page))
	}
	if p.DataSrc != "" {
		attrs = append(attrs, "data_src="+quoteAttr(p.DataSrc))
	}
	if p.Selector != "" {
		attrs = append(attrs, "selector="+quoteAttr(p.Selector))
	}
	if p.Viewport.W > 0 {
		attrs = append(attrs, "viewport="+quoteAttr(fmt.Sprintf("%.0fx%.0f", p.Viewport.W, p.Viewport.H)))
	}
	if p.Theme != "" {
		attrs = append(attrs, "theme="+quoteAttr(p.Theme))
	}

	var b strings.Builder
	b.WriteString("<selection " + strings.Join(attrs, " ") + ">")
	if p.OuterHTML != "" {
		removed, dom := "data-src", artifacts.StripInjectedAttrs(p.OuterHTML)
		if src != nil && src.Destamped != "" {
			// stamp 版本：data-nid 也是服务端写的（stamping），源码里没有。
			removed, dom = "data-src "+src.Destamped, artifacts.StripInjectedAndStampedAttrs(p.OuterHTML)
		}
		b.WriteString("\n<dom injected_removed=" + quoteAttr(removed) + ">\n")
		b.WriteString(dom)
		b.WriteString("\n</dom>")
	} else if p.Text != "" {
		b.WriteString("\n<text>")
		b.WriteString(escapeXMLText(p.Text))
		b.WriteString("</text>")
	}
	if src != nil {
		if src.Context != "" {
			destamp := ""
			if src.Destamped != "" {
				destamp = " destamped=" + quoteAttr(src.Destamped)
			}
			fmt.Fprintf(&b, "\n<source path=%s line=\"%d\" col=\"%d\" context=\"3\"%s>\n", quoteAttr(src.Path), src.Line, src.Col, destamp)
			b.WriteString(escapeXMLText(src.Context))
			b.WriteString("\n</source>")
		} else if src.Error != "" {
			fmt.Fprintf(&b, "\n<source path=%s error=%s />", quoteAttr(src.Path), quoteAttr(src.Error))
		}
	}
	if len(p.Styles) > 0 {
		if raw, err := json.Marshal(p.Styles); err == nil {
			b.WriteString("\n<styles>")
			b.Write(raw)
			b.WriteString("</styles>")
		}
	}
	b.WriteString("\n</selection>")
	return b.String()
}

// escapeXMLText 正文转义：只转 `& < >`，不转引号（正文不是属性值，转义引号只会让模型
// 看到 `&quot;` 这种源码里不存在的字符，改稿时照抄就错）。
func escapeXMLText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// quoteAttr 属性值转义（双引号包裹）：页面里的 class/文案带引号、尖括号是常态，
// 不转义会让整段 <selection> 变成不可解析的标签汤。
func quoteAttr(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
		"\n", " ",
		"\r", " ",
	)
	return `"` + r.Replace(s) + `"`
}

// firstTextBlockIndex 第一条文本块的下标（-1 = 全无文本，例如纯图片消息）。
func firstTextBlockIndex(blocks []core.Content) int {
	for i := range blocks {
		if blocks[i].Type == core.ContentTypeText {
			return i
		}
	}
	return -1
}

// artifactPreviewSrcPath 预览视图的稳定身份（与前端 artifactSrcPath 逐字一致）。
//
// version<=0 表示跟随 latest；钉住版本必须带 @vN —— 前端 Board FocusView 的映射
// 按这两个键分别写入，事件里少一个字段就只能靠猜。
func artifactPreviewSrcPath(id artifacts.ArtifactID, version int) string {
	if version > 0 {
		return fmt.Sprintf("artifact:%s@v%d", id, version)
	}
	return fmt.Sprintf("artifact:%s", id)
}

// ——————————————————————————— preview / cover（P3 / §6.6、§10.1） ———————————————————

// artifacts/artifactCoverMaxBytes 封面 data URL 的字节上限（§6.5：封面是缩略图，
// 超过 256KB 说明编码器给了一张原图，直接塞进 data URL 会让 IPC 行变成几 MB）。
const artifactCoverMaxBytes = 256 << 10

// previewHost 取（必要时起）某个工作区的预览宿主。
//
// 顺序很关键：**先拿 store 再拿锁起宿主**。artifactStore 自己也拿 artifactMu，
// 如果在锁内调它就会自锁死。
func (m *manager) previewHost(ws, wsKey string) (*PreviewHost, error) {
	st, err := m.artifactStore(ws)
	if err != nil {
		return nil, err
	}
	m.artifactMu.Lock()
	defer m.artifactMu.Unlock()
	if h := m.previewHosts[ws]; h != nil {
		return h, nil
	}
	if m.previewHosts == nil {
		m.previewHosts = make(map[string]*PreviewHost)
	}
	h, err := NewPreviewHost(st, wsKey,
		// 选区上报（S1）：页面 → 宿主 → 渲染层的一条事件。
		//
		// 宿主**不**直接写引用表：引用表的唯一写点仍是 artifact_cmd_selection（前端带着
		// 用户看到的 chip 一起提交）。否则会出现"页面里选了、chip 不在"，但桥里已有 refs
		// 的隐式状态 —— 用户删不掉它，下一条消息还会带着它注入。
		// 运行时报错（§15 自检采集端）：按产物记最近 N 条，详情抽屉展示。
		// 只留内存（进程重启即清）：它是"这次预览跑出来的事实"，不是版本库的持久属性。
		WithPreviewRuntimeErrorSink(func(ev PreviewRuntimeError) {
			m.rememberRuntimeError(ws, ev)
		}),
		WithPreviewSelectionSink(func(sel PreviewSelection) {
			m.out.writeLine(map[string]any{
				"event_type": "artifact_selection",
				"workspace":  ws,
				// session_id（B10）：打开这个预览的会话。前端只认 activeSessionId 一致的
				// 事件 —— 否则 A 会话预览里选中的元素会漂到 B 会话的 Composer 上。
				"session_id": sel.SessionID,
				// src_path（Phase 3 §5.5）：预览视图的稳定身份（artifact:<id>[@vN]）。
				// Board 的 FocusView 靠它把 DOM 选区映射回 (boardId,nodeId)；老桥没有
				// 这个字段时前端只按 chip 的 artifact+version 反查映射，不猜节点。
				"src_path": artifactPreviewSrcPath(sel.ArtifactID, sel.Version),
				"artifact": string(sel.ArtifactID),
				"version":  sel.Version,
				// message 原样透传 inspector 的 JSON（含 kind/refs/text…）：
				// 解析职责在前端（它要知道 8 种 kind 的字段差异），bridge 只做搬运。
				"message": sel.Raw,
			})
		}),
		// Inspector 握手/能力事件（§5.1）：ready → 能力可用；enabled/disabled → 状态机；
		// design_focus_composer → 页面把焦点还给了输入框。前端据此决定按钮态与置灰原因，
		// bridge 只做转发（它不懂 Inspector 的内部状态，也不该懂）。
		WithPreviewInspectorSink(func(ev PreviewInspector) {
			m.out.writeLine(map[string]any{
				"event_type": "artifact_inspector",
				"workspace":  ws,
				"session_id": ev.SessionID,
				"artifact":   string(ev.ArtifactID),
				"version":    ev.Version,
				"message":    ev.Raw,
			})
		}),
		WithPreviewLogger(func(format string, args ...any) {
			// 预览宿主的日志全是"本该不发生的请求"（错签名、跨源、跨工作区）。
			// 走 stderr：既不污染 stdout 的 IPC 协议，也不会让前端为它渲染卡片。
			fmt.Fprintf(os.Stderr, "[PREVIEW] "+format+"\n", args...)
		}))
	if err != nil {
		return nil, err
	}
	m.previewHosts[ws] = h
	return h, nil
}

// previewHostIfAny 只查不起（publish 推 reload、delete 之类不该顺手开端口）。
func (m *manager) previewHostIfAny(ws string) *PreviewHost {
	m.artifactMu.Lock()
	defer m.artifactMu.Unlock()
	return m.previewHosts[ws]
}

// designBoardsWithManifest 把 design.json 的标题/顺序/尺寸合并到文件事实派生的画板列表。
//
// DesignCapabilityFor 是纯函数（只有版本文件路径，没有字节），所以它只能给出 id/entry；
// 标题是 design.json 的标注，必须在 bridge 这一层补。解析失败时**保留文件事实**：
// 一份坏 manifest 不该让预览打不开，画板仍可按 id 显示。
func designBoardsWithManifest(st *artifacts.Store, id artifacts.ArtifactID, version int, root string, boards []artifacts.Board) []artifacts.Board {
	if len(boards) == 0 {
		return boards
	}
	raw, err := st.ReadVersionFile(id, version, path.Join(root, artifacts.DesignManifestFile))
	if err != nil {
		return boards
	}
	m, err := artifacts.ParseDesignManifest(raw)
	if err != nil {
		return boards
	}
	return artifacts.MergeDesignManifest(boards, m)
}

// artifactCmdPreview `artifact_cmd_preview`：给一个产物/版本换一条可打开的预览地址。
//
// 返回 `{ok, url, viewToken, expiresAt, version, versionId, design}`：
//   - url 是**带签名**的首跳地址（10 分钟有效）；
//   - viewToken 是视图令牌，前端可缓存用于 SSE 重连；
//   - expiresAt 只是首跳的有效期（RFC3339）—— 页面本身由 Cookie 接管（§10.1 / R17），
//     前端不该把 expiresAt 当成"标签多久失效"；
//   - version/versionId 是**真正打开的那一版**（入参 version=0 表示"最新"，前端要回填）；
//   - design 是能力对象（§3.3）：按钮亮不亮、置灰说什么，全看它。
//
// session_id（B10）：打开预览的会话，存进视图令牌。页面后来的选区上报靠视图 Cookie
// 反查出它，事件带着 session_id 回到前端，于是"在 A 会话的预览里选中"不会漂到 B。
func (m *manager) artifactCmdPreview(c command) {
	ws, wsKey, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	h, err := m.previewHost(ws, wsKey)
	if err != nil {
		m.respCode(c, false, "起预览服务失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	open, err := h.Open(id, intNum(c.Payload, "version", 0), strings.TrimSpace(str(c.Payload, "entry")), strings.TrimSpace(str(c.Payload, "session_id")))
	if err != nil {
		if errors.Is(err, artifacts.ErrArtifactNotFound) || errors.Is(err, artifacts.ErrVersionNotFound) {
			m.respCode(c, false, "产物或版本不存在", codeArtifactNotFound, nil)
			return
		}
		if errors.Is(err, ErrPreviewCrossWorkspace) {
			m.respCode(c, false, "产物不属于当前工作区", codeArtifactBadRequest, nil)
			return
		}
		if errors.Is(err, artifacts.ErrFileNotFound) || errors.Is(err, artifacts.ErrInvalidPath) {
			m.respCode(c, false, "入口不存在或不在工作区内: "+err.Error(), codeArtifactEntryMissing, nil)
			return
		}
		artifactRespErr(c, m, err)
		return
	}
	// 入口用**这次打开的文件**（open.EntryRel）：同一版里点开第二块画板时，
	// 能力判定必须看那块板，而不是 manifest 声明的入口页。
	//
	// EntryRel 是"入口目录相对"的写法（previewEntryRel 的返回值），而 DesignInfo.entry
	// 的契约是**工作区相对**路径 —— 这里还原成 manifest 键，避免同一个字段两种坐标系。
	docRel := open.Version.Entry
	if open.EntryRel != "" {
		if _, ok := open.Version.Files[open.EntryRel]; ok {
			docRel = open.EntryRel // 调用方直接给了 manifest 键
		} else {
			docRel = path.Join(path.Dir(open.Version.Entry), open.EntryRel)
		}
	}
	design := artifacts.DesignCapabilityFor(open.Artifact, open.Version, docRel, open.Partial)
	if open.Artifact.Type == artifacts.TypeDesign {
		// previewHost 自己持有 store，但 m.artifactStores 可能还没登记（首次预览）；
		// 用 artifactStore 走同一条懒打开路径，否则标题合并会因为 st=nil 静默跳过。
		if st, serr := m.artifactStore(ws); serr == nil && st != nil {
			root := artifacts.ArtifactRootFor(open.Version.Entry, artifacts.TypeDesign)
			design.Boards = designBoardsWithManifest(st, open.Artifact.ID, open.Version.Version, root, design.Boards)
		}
	}
	m.resp(c, true, "", map[string]any{
		"ok":        true,
		"url":       open.URL,
		"viewToken": open.ViewToken,
		"expiresAt": open.ExpiresAt.UTC().Format(time.RFC3339),
		"version":   open.Version.Version,
		"versionId": open.Version.VersionID,
		"design":    design,
	})
}

// artifactCmdCover `artifact_cmd_cover`：把封面字节转成 data URL（§6.6）。
//
// 为什么回 data URL 而不是文件路径：IPC 的接收侧（渲染进程）不该拿到任意文件路径，
// 而封面本来就是几十 KB 的缩略图 —— 一次内联比"给路径 + 再开一个协议处理器"简单得多。
// 超过 256KB 说明封面不是缩略图，回 TOO_LARGE 让前端走截图队列重建。
func (m *manager) artifactCmdCover(c command) {
	ws, _, ok := m.artifactOptionalWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	a, err := st.Get(id)
	if err != nil {
		m.respCode(c, false, "产物不存在", codeArtifactNotFound, nil)
		return
	}
	version := intNum(c.Payload, "version", 0)
	if version <= 0 {
		version = a.Latest
	}
	data, err := st.CoverBytes(id, version)
	if err != nil {
		// 还没生成封面是**正常状态**（自检/截图队列可能没跑过），不是错误路径的 bug。
		m.respCode(c, false, fmt.Sprintf("该版本还没有封面（%s v%d）", id, version), codeArtifactNotFound, nil)
		return
	}
	if len(data) > artifactCoverMaxBytes {
		m.respCode(c, false, fmt.Sprintf("封面过大（%d 字节，上限 256KB）", len(data)), codeArtifactTooLarge, nil)
		return
	}
	mime := artifactCoverMime(st, id, version, data)
	sum := sha256.Sum256(data)
	m.resp(c, true, "", map[string]any{
		"ok":      true,
		"dataUrl": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data),
		"bytes":   len(data),
		"hash":    hex.EncodeToString(sum[:]),
		"mime":    mime,
		// version 回给调用方：前端缓存键是 `${id}@${hash}`，而"这张图是哪一版"决定
		// 卡片要不要继续标「封面待更新」（CoverVersion < Latest）。不回的话调用方
		// 只能拿自己请求时的猜测值写回，旧版本请求会被当成最新版本。
		"version": version,
	})
}

// artifactCoverMime 判封面 MIME：先按字节嗅探，再用文件扩展名兜两处嗅探不了的情况。
//
// 为什么不能只靠扩展名：`store.CoverPath` 支持 webp/png/jpg/svg 四种，而 svg 的字节
// 嗅探结果是 `text/xml` —— 直接塞进 data URL 会被 `<img>` 当文本拒掉。
// 为什么不能只靠嗅探：空/极短文件（损坏的封面）嗅探不出东西，退回 octet-stream 更诚实。
func artifactCoverMime(st *artifacts.Store, id artifacts.ArtifactID, version int, data []byte) string {
	mime := http.DetectContentType(data)
	if i := strings.IndexByte(mime, ';'); i > 0 {
		mime = strings.TrimSpace(mime[:i])
	}
	if p, ok := st.CoverPath(id, version); ok && strings.EqualFold(filepath.Ext(p), ".svg") {
		return "image/svg+xml"
	}
	if mime == "" || mime == "application/octet-stream" {
		return "application/octet-stream"
	}
	return mime
}

// ——————————————————————————— cover_put ———————————————————————————

// artifactCmdCoverPut `artifact_cmd_cover_put`：把主进程**已经截好**的封面写进版本库（§14.15.4）。
//
// 为什么需要这条命令，而不是让主进程直接写文件：封面的元数据（CoverVersion / CoverHash）
// 是版本库的一部分 —— 只有 Store.PutCover 会同时落 blob、写版本目录、更新 meta 与 journal。
// 主进程自己写 cover.png 的话，卡片会读到"文件在但 coverHash 为空"的半状态，于是下次
// 进页又生成一遍（永远转不完），而删除/GC 也不认这张图。
//
// 路径闸（必须）：调用方给的 path 必须**逐字命中** `<ws>/.artifacts/<id>/v<N>/cover.<ext>`。
// 少了这道校验，这条命令就是"往工作区任意位置写 png"的写原语 —— 与 §6.7 的 ENTRY_OUTSIDE
// 同一意图：写入点只认一个目录，别处一律拒绝。
func (m *manager) artifactCmdCoverPut(c command) {
	ws, _, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	version := intNum(c.Payload, "version", 0)
	if version <= 0 {
		m.respCode(c, false, "version 必须为正整数（封面绑定到具体版本）", codeArtifactBadRequest, nil)
		return
	}
	raw := strings.TrimSpace(str(c.Payload, "path"))
	if raw == "" {
		m.respCode(c, false, "path 为空", codeArtifactBadRequest, nil)
		return
	}
	if !filepath.IsAbs(raw) {
		m.respCode(c, false, "path 必须是绝对路径", codeArtifactBadRequest, nil)
		return
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(raw), "."))
	switch ext {
	case "png", "jpg", "jpeg":
	default:
		m.respCode(c, false, "封面只接受 cover.(png|jpg|jpeg)", codeArtifactBadRequest, nil)
		return
	}
	if err := m.artifactWriteGate(ws); err != nil {
		artifactRespErr(c, m, err)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	a, err := st.Get(id)
	if err != nil {
		artifactRespErr(c, m, err) // ErrArtifactNotFound → NOT_FOUND（未知 id 直接拒）
		return
	}
	// 版本必须真实存在：CoverVersion 会写回 meta，指向一个不存在的版本等于给卡片
	// 发一张"永远待更新"的封面（那个版本号永远不会被发布出来）。
	if version > a.Latest {
		m.respCode(c, false, fmt.Sprintf("版本不存在（%s 最新是 v%d）", id, a.Latest), codeArtifactNotFound, nil)
		return
	}
	if _, serr := os.Stat(st.ManifestPath(id, version)); serr != nil {
		m.respCode(c, false, fmt.Sprintf("版本不存在（%s v%d）", id, version), codeArtifactNotFound, nil)
		return
	}
	want, ok := st.CoverFilePath(id, version, ext)
	if !ok {
		m.respCode(c, false, "封面路径不合法", codeArtifactBadRequest, nil)
		return
	}
	if !sameArtifactPath(raw, want) {
		m.respCode(c, false, "封面必须写在 "+want, codeArtifactEntryOutside, nil)
		return
	}
	data, rerr := os.ReadFile(want)
	if rerr != nil {
		m.respCode(c, false, "读封面文件失败: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}
	if len(data) == 0 {
		m.respCode(c, false, "封面文件为空", codeArtifactBadRequest, nil)
		return
	}
	// 与读路径同一个上限：写进来一张 3MB 的图，读的时候只会得到 TOO_LARGE —— 那是把
	// 失败推给下一个调用方。在写入点就拒绝，错误留在真正做错的那一步。
	if len(data) > artifactCoverMaxBytes {
		m.respCode(c, false, fmt.Sprintf("封面过大（%d 字节，上限 256KB）", len(data)), codeArtifactTooLarge, nil)
		return
	}
	hash, perr := st.PutCover(id, version, data, ext)
	if perr != nil {
		artifactRespErr(c, m, perr)
		return
	}
	m.resp(c, true, "", map[string]any{
		"ok":      true,
		"hash":    hash,
		"version": version,
		"bytes":   len(data),
		"path":    want,
	})
	// 其他窗口/标签的卡片要就地换图（§7.2 的 artifact_cover_ready）：事件只带
	// {id, version, hash}，图本身仍走 artifact_cmd_cover 的 data URL（不新开协议）。
	// 形状按文档的 `{id, version, hash}`，另带 artifact_id/workspace 供日志归因。
	m.out.writeLine(map[string]any{
		"event_type":  "artifact_cover_ready",
		"id":          string(id),
		"artifact_id": string(id),
		"workspace":   ws,
		"version":     version,
		"hash":        hash,
	})
}

// sameArtifactPath 判两个绝对路径是否指向同一个文件位置。
//
// 为什么不能只比 filepath.Clean：macOS 的 `/var` 是 `/private/var` 的软链接，同一个
// 工作区经两条路径打开时（`~/work` vs `/Volumes/...`）字符串永远不相等。父目录解析
// 软链接后再比一次，覆盖"工作区路径带链接"这一整类误判；文件本身可能还不存在
// （刚截完图时通常已经存在，但不能假设），所以只解析父目录。
func sameArtifactPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	pa, aerr := filepath.EvalSymlinks(filepath.Dir(ca))
	pb, berr := filepath.EvalSymlinks(filepath.Dir(cb))
	if aerr != nil || berr != nil {
		return false
	}
	return filepath.Join(pa, filepath.Base(ca)) == filepath.Join(pb, filepath.Base(cb))
}

// ——————————————————— whiteboard / board（结构化文档命令） ———————————————————

// artifactDocCommand 描述一类"入口是一份 JSON 文档"的产物命令（whiteboard.json / board.json）。
//
// 为什么抽成一份而不是复制两套 get/save：这里的路径推导、CAS、原子写、回滚、闭包、
// 发布与事件是**安全逻辑**。复制之后，修好白板的一条漏洞不会自动修好 Board —— 两套
// 写序必然在某次改动后分叉（"白板回滚了、Board 没回滚"是用户会真的丢数据的那种分叉）。
// 两个 spec 只保留真正的差异：类型、入口文件名、字段名、校验函数、错误码、文案名词。
//
// 加一种新文档类型时只允许加数据（spec），不要在 artifactCmdDocGet/Save 里写 if。
type artifactDocCommand struct {
	typ     string
	file    string
	rootFor func(entry string) string
	// validateGet get 路径的文档校验；nil = 只校验 JSON 可解析。
	//
	// 白板是 nil：旧场景的语义问题（未知元素 type 之类）由前端模型按缺省值兜底，
	// 把它升级成命令失败会让"能打开的白板"突然打不开（回归）。
	// Board 不是 nil：结构化文档缺节点/悬空边会让画布静默少东西，必须 fail closed。
	validateGet func(raw []byte) error
	// validateSave save 路径的文档校验（两条命令都必调，非法文档一律 BAD_REQUEST）。
	validateSave func(raw []byte) error
	// entryOK 入口文件名校验（nil = 不校验，保留旧白板的行为）。
	//
	// Board 必须非 nil：写盘位置是 BoardRootFor(entry)/board.json，若 entry 本身不是
	// board.json，保存成功也会留下一个"声明入口 ≠ 文档入口"的产物（预览打开 index.html，
	// Board 命令读 board.json），属于坏数据，fail closed。
	entryOK func(entry string) bool
	// label 错误文案里的类型名（"白板" / " Board"）。英文带前导空格是排版：
	// 中文文案里"不是Board"要写成"不是 Board"。
	label string
	// getNoun get 的错误文案里的文档名词（"场景" / "Board 文档"）。
	getNoun string
	// saveNoun save 的错误文案里的文档名词（"场景" / "文档"）。
	saveNoun string
	// writeTarget save 的"不能写入<writeTarget>"（"白板场景" / "Board 文档"）。
	writeTarget string
	// docDesc "…为空（必须是<docDesc>）"里的说明。
	docDesc string
	// payloadKey / replyKey 请求与回执里的文档字段（scene / board）。
	payloadKey string
	replyKey   string
	// notFoundCode 这一版里没有 <file>；invalidCode 文件在但内容不合法（仅 get）。
	notFoundCode string
	invalidCode  string
	// newerCode 文档 schema 比本进程新时的码（空 = 不区分，按 invalidCode/BAD_REQUEST）。
	//
	// Board 用 BOARD_SCHEMA_NEWER：修法是升级客户端，不是改 JSON（计划 §4.6.5）。
	// 白板留空：它的 schema 只认 1，且场景语义由前端兜底，没有"更新版本"这条路。
	newerCode string
	// prepareSave save 路径的"校验 + 归一"（nil = 只做 validateSave）。
	//
	// Board 用它一趟解码完成两件事：校验 schema 1/2，并把 schema 1 升成 2（统一写 2，
	// 计划 §2.10）。分成"先 validateSave 再归一"会把同一份 4 MiB 文档解两遍，更重要的是
	// 校验的形状与写盘的形状会各自演进 —— 那种分叉只在某个边界文档上才暴露。
	prepareSave func(raw []byte) ([]byte, error)
	// getExtra get 回执里的额外字段（nil = 不加）。
	//
	// Board 用它带 schemaUpgraded：前端据此知道读到的旧板要不要在内存里升级
	// （计划 §4.6.4 的 `{doc, version, schemaUpgraded}`）。
	getExtra func(raw []byte) (map[string]any, error)
}

// docErrCode 文档校验错误 → 命令码。
//
// "schema 比本进程新"优先于一切：它是唯一一种**改请求修不好**的失败（只能升级客户端），
// 所以不能落到 BAD_REQUEST/"改 JSON 再试"那一堆里（计划 §4.6.5）。
func docErrCode(spec artifactDocCommand, err error, fallback string) string {
	if spec.newerCode != "" && errors.Is(err, artifacts.ErrBoardSchemaNewer) {
		return spec.newerCode
	}
	return fallback
}

// whiteboardDocCommand 旧白板（Whiteboard Slice 2，计划 §6）。
//
// 行为与抽 helper 之前逐字一致：入口 whiteboard.json、type=whiteboard、
// WHITEBOARD_NOT_FOUND、get 只校验 JSON 可解析（不校验场景语义）。
var whiteboardDocCommand = artifactDocCommand{
	typ:          artifacts.TypeWhiteboard,
	file:         artifacts.WhiteboardFile,
	rootFor:      artifacts.WhiteboardRootFor,
	validateSave: artifacts.ValidateWhiteboardScene,
	label:        "白板",
	getNoun:      "场景",
	saveNoun:     "场景",
	writeTarget:  "白板场景",
	docDesc:      "白板场景对象",
	payloadKey:   "scene",
	replyKey:     "scene",
	notFoundCode: codeWhiteboardNotFound,
	invalidCode:  codeWhiteboardNotFound,
}

// artifactCmdWhiteboardGet `artifact_cmd_whiteboard_get`：读一个白板版本的场景（只读）。
//
// 实现与 board_get 共用 artifactCmdDocGet（读序、路径推导、错误码翻译只有一份）。
func (m *manager) artifactCmdWhiteboardGet(c command) {
	m.artifactCmdDocGet(c, whiteboardDocCommand)
}

// artifactCmdWhiteboardSave `artifact_cmd_whiteboard_save`：场景落盘 + 发布新版本。
//
// 实现与 board_save 共用 artifactCmdDocSave（写序、CAS、回滚只有一份）。
func (m *manager) artifactCmdWhiteboardSave(c command) {
	m.artifactCmdDocSave(c, whiteboardDocCommand)
}

// artifactCmdDocGet 读一个"入口是 JSON 文档"的产物版本（只读）。
//
// 入参 `{workspace, id, version?}`（version 缺省 = Latest）；回执
// `{ok, id, version, versionId, entry, <replyKey>}`。字段名是 **camelCase 的 versionId**：
// 这条命令的消费方是编辑器页面（`ArtifactWhiteboardGetReply.versionId` /
// `ArtifactBoardGetReply.versionId`），与产物管理页那几条的 `version_id` 不是同一个
// 前端类型，不要为了"看起来统一"改掉它。
//
// 判定顺序固定（每一种失败都有独立的码）：
//  1. 产物必须存在且属于这个工作区 —— NOT_FOUND；
//  2. type 必须匹配 —— 否则 BAD_REQUEST（产物在，只是类型不对；说 NOT_FOUND 会让
//     前端以为卡片被删了）；
//  3. 版本必须在 —— VERSION_GONE（被保留策略回收）；
//  4. <file> 必须在**这一版的快照里** —— notFoundCode；
//  5. 字节必须是合法 JSON；spec.validateGet 非 nil 时还要通过文档校验 ——
//     文档在但内容不合法 → invalidCode（fail closed，绝不把坏文档当 ok 回给前端）。
//
// 读的是版本快照而不是磁盘（§16.2 约束 1）：用户回看 v3 时必须看到 v3 的字节，否则
// "看旧版本"和"看当前文件"会给出同一个结果，版本库就成了摆设。
func (m *manager) artifactCmdDocGet(c command, spec artifactDocCommand) {
	// 读类：workspace 可选（全局库），给了也不按来源工作区拒绝。
	ws, _, ok := m.artifactOptionalWorkspace(c)
	if !ok {
		return
	}
	// id 是其他产物命令的叫法；artifact_id 与工具参数同名，两个都收（脚本/模型各用各的）。
	rawID := strings.TrimSpace(str(c.Payload, "id"))
	if rawID == "" {
		rawID = strings.TrimSpace(str(c.Payload, "artifact_id"))
	}
	id := artifacts.ArtifactID(rawID)
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	st, serr := m.artifactStore(ws)
	if serr != nil {
		m.respCode(c, false, "打开产物库失败: "+serr.Error(), codeArtifactBadRequest, nil)
		return
	}
	a, gerr := st.Get(id)
	if gerr != nil {
		artifactRespErr(c, m, gerr)
		return
	}
	if a.Type != spec.typ {
		m.respCode(c, false, "这个产物不是"+spec.label+"（type="+a.Type+"）", codeArtifactBadRequest, nil)
		return
	}
	version := intNum(c.Payload, "version", a.Latest)
	if version <= 0 {
		version = a.Latest
	}
	if version <= 0 {
		m.respCode(c, false, "这个产物还没有任何版本", codeArtifactVersionGone, nil)
		return
	}
	b, man, ok := m.artifactDocVersionBytes(c, spec, st, a, version)
	if !ok {
		return
	}
	data := map[string]any{
		"ok":        true,
		"id":        string(id),
		"version":   version,
		"versionId": man.VersionID,
		"entry":     a.Entry,
		// 原样字节：不重排、不缩进。前端把文档当真相源，任何重编码都会让"保存"
		// 变成一次假 diff（用户改了一个字，整份文件都变了）。
		spec.replyKey: json.RawMessage(b),
	}
	// 额外字段（Board 的 schemaUpgraded）在**校验通过之后**算：它们是对同一份字节的
	// 另一次判读，失败说明前面那条校验与它不一致（fail closed，不把半份回执发出去）。
	if spec.getExtra != nil {
		extra, xerr := spec.getExtra(b)
		if xerr != nil {
			m.respCode(c, false, spec.file+" 不合法: "+xerr.Error(), docErrCode(spec, xerr, spec.invalidCode), nil)
			return
		}
		for k, v := range extra {
			data[k] = v
		}
	}
	m.resp(c, true, "", data)
}

// artifactCmdDocSave 把前端编辑后的文档落盘 + 发布新版本。
//
// 入参 `{workspace, id, base_version?, <payloadKey>, session_id?}`；回执
// `{ok, version, versionId, entry}`。
//
// 写序与 artifact_cmd_publish / design_apply 完全一致（§5.7 唯一写序）：
// 校验 → 只读闸 → 备份旧字节 → 原子写源码 → CollectClosure → PublishCollected；
// 任何一步失败都把源码恢复原字节。**绝不手写 `.artifacts/`**：新版本只能由版本库产生。
//
// base_version 的语义（与 design_apply 的差别）：这里 **0 = 不校验**（首次保存时前端
// 还不知道版本号，强制它先 get 一次只是多一个来回）；>0 且 != Latest → VERSION_CONFLICT
// 并回 current_version，前端提示"这一版已过期，请刷新"。所以它不是可选的严谨性，
// 而是"用户眼前这一版"的 CAS 基准。
func (m *manager) artifactCmdDocSave(c command, spec artifactDocCommand) {
	ws, wsKey, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	rawID := strings.TrimSpace(str(c.Payload, "id"))
	if rawID == "" {
		rawID = strings.TrimSpace(str(c.Payload, "artifact_id"))
	}
	if strings.TrimSpace(rawID) == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	doc, derr := artifactDocBytes(c.Payload[spec.payloadKey], spec)
	if derr != nil {
		m.respCode(c, false, derr.Error(), codeArtifactBadRequest, nil)
		return
	}
	// 文档不合法 = 请求形状错误（BAD_REQUEST），不是 ENTRY_OUTSIDE/TOO_LARGE：
	// 前端/模型据 message 改 JSON 后重试，换一个码只会让它去查别的地方。
	//
	// 唯一的例外是 schema 比本进程新（BOARD_SCHEMA_NEWER）：那不是这份文档写错了，
	// 是**读它的程序**旧了（计划 §4.6.5）。
	if spec.prepareSave != nil {
		// prepareSave 同时做校验与归一（Board：schema 1/2 → 3），所以不再调 validateSave。
		// 写盘的是它返回的字节而不是请求里的字节 —— 这是"统一写 2"的唯一实现处。
		out, perr := spec.prepareSave(doc)
		if perr != nil {
			m.respCode(c, false, perr.Error(), docErrCode(spec, perr, codeArtifactBadRequest), nil)
			return
		}
		doc = out
	} else if verr := spec.validateSave(doc); verr != nil {
		m.respCode(c, false, verr.Error(), docErrCode(spec, verr, codeArtifactBadRequest), nil)
		return
	}
	st, a, ok := m.artifactDocTarget(c, spec, ws, wsKey, rawID)
	if !ok {
		return
	}
	base := intNum(c.Payload, "base_version", 0)
	if base > 0 && base != a.Latest {
		m.respCode(c, false, fmt.Sprintf("这一版已过期（当前 v%d）", a.Latest), codeArtifactVersionConflict,
			map[string]any{"current_version": a.Latest})
		return
	}
	m.artifactDocCommit(c, spec, ws, wsKey, st, a, doc, nil)
}

// artifactDocTarget 写类文档命令的公共前置：只读闸 → 版本库 → 产物 → 类型 → 入口名。
//
// 顺序是契约的一部分：先过只读闸（另一个窗口在写 → READONLY，连版本库都不打开），
// 再看产物在不在（NOT_FOUND），最后才是"这不是 Board"（BAD_REQUEST）。失败时已经发过
// 响应，调用方直接 return。
//
// save 与 board_apply 共用：两条命令的差别只在"文档字节从哪来"，前置判定必须只有一份
// —— 复制之后，某次给 save 补的检查不会自动出现在 apply 上（"save 拒绝、apply 放行"
// 是能把坏文档写进版本库的那种分叉）。
func (m *manager) artifactDocTarget(c command, spec artifactDocCommand, ws, wsKey, rawID string) (*artifacts.Store, artifacts.Artifact, bool) {
	if err := m.artifactWriteGate(ws); err != nil {
		artifactRespErr(c, m, err)
		return nil, artifacts.Artifact{}, false
	}
	st, serr := m.artifactStore(ws)
	if serr != nil {
		m.respCode(c, false, "打开产物库失败: "+serr.Error(), codeArtifactBadRequest, nil)
		return nil, artifacts.Artifact{}, false
	}
	a, gerr := st.Get(artifacts.ArtifactID(rawID))
	if gerr != nil {
		artifactRespErr(c, m, gerr)
		return nil, artifacts.Artifact{}, false
	}
	if a.Type != spec.typ {
		m.respCode(c, false, "这个产物不是"+spec.label+"（type="+a.Type+"），不能写入"+spec.writeTarget, codeArtifactBadRequest, nil)
		return nil, artifacts.Artifact{}, false
	}
	if spec.entryOK != nil && !spec.entryOK(a.Entry) {
		// 入口不是文档文件：写盘位置由 BoardRootFor(entry) 推导，保存会成功但产物
		// 永远处于"声明入口 ≠ 文档入口"的状态。这不是可修的数据，只能重新发布。
		m.respCode(c, false, "产物入口不是 "+spec.file+"（entry="+a.Entry+"），不能保存"+spec.writeTarget, codeArtifactBadRequest, nil)
		return nil, artifacts.Artifact{}, false
	}
	return st, a, true
}

// artifactDocVersionBytes 读一个版本里的文档字节（board_get 与 board_apply 共用）。
//
// 判定顺序固定（每一种失败都有独立的码）：
//  1. 版本必须在 —— VERSION_GONE（被保留策略回收）；
//  2. <file> 必须在**这一版的快照里** —— notFoundCode；
//  3. 字节必须是合法 JSON；spec.validateGet 非 nil 时还要通过文档校验 ——
//     文档在但内容不合法 → invalidCode（fail closed，绝不把坏文档当 ok 回给调用方）。
//
// 失败时已经发过响应，调用方直接 return。
func (m *manager) artifactDocVersionBytes(c command, spec artifactDocCommand, st *artifacts.Store, a artifacts.Artifact, version int) ([]byte, artifacts.ArtifactVersion, bool) {
	man, merr := st.ReadManifest(a.ID, version)
	if merr != nil {
		artifactRespErr(c, m, merr)
		return nil, artifacts.ArtifactVersion{}, false
	}
	// manifest 的键是**工作区相对**路径，spec.file 只是文件名：拼上根目录才是
	// 版本里的那个键（ReadVersionFile 不做"入口目录相对 → 工作区相对"的换算）。
	rel := path.Join(spec.rootFor(a.Entry), spec.file)
	b, rerr := st.ReadVersionFile(a.ID, version, rel)
	if rerr != nil {
		if errors.Is(rerr, artifacts.ErrFileNotFound) {
			m.respCode(c, false, "这一版里没有 "+rel+"（不是"+spec.label+"版本）", spec.notFoundCode, nil)
			return nil, man, false
		}
		artifactRespErr(c, m, rerr)
		return nil, man, false
	}
	if !json.Valid(b) {
		// 文档坏了（手改过源码、或被别的路径发布进来的非 JSON）：不能当 json.RawMessage
		// 塞进回包 —— writeLine 的 json.Marshal 会失败，那条响应会**静默消失**，
		// 前端永远等不到回包（比一个明确的错误码糟得多）。
		m.respCode(c, false, spec.file+" 不是合法 JSON，无法作为"+spec.getNoun+"返回", spec.notFoundCode, nil)
		return nil, man, false
	}
	if spec.validateGet != nil {
		if verr := spec.validateGet(b); verr != nil {
			// fail closed：字节读得出来不等于能用。前端拿到坏文档会按缺省值画出半块
			// 板子，用户再保存一次就把坏文档固化了。
			m.respCode(c, false, spec.file+" 不合法: "+verr.Error(), docErrCode(spec, verr, spec.invalidCode), nil)
			return nil, man, false
		}
	}
	return b, man, true
}

// artifactDocCommit 文档写序（§5.7 唯一写序）：路径校验 → 备份旧字节 → 原子写 →
// 闭包 → 发布 → 失败回滚 → 预览 reload → artifact_published → 回执。
//
// save（前端交整份文档）与 board_apply（服务端算文档）共用：两条命令的差别只在
// "doc 字节从哪来"。写序必须只有一份 —— "保存会回滚、apply 不回滚"这种分叉，是用户
// 真的会丢数据的地方。
//
// extra 是回执里额外的字段（apply 的 applied/skipped）；nil = 只有 save 的四件套。
func (m *manager) artifactDocCommit(c command, spec artifactDocCommand, ws, wsKey string, st *artifacts.Store, a artifacts.Artifact, doc []byte, extra map[string]any) {
	// 写盘位置由入口推导（rootFor 是唯一实现），再过一次工作区包含校验：
	// 产物 entry 来自版本库的 meta.json，而 meta 在磁盘上（用户可改），不能默认它干净。
	root, rerr := ensureArtifactGlobalRoot()
	if rerr != nil {
		m.respCode(c, false, "全局产物根不可用: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}
	rel := path.Join(spec.rootFor(a.Entry), spec.file)
	abs, jerr := artifactJoinRoot(root, rel)
	if jerr != nil {
		m.respCode(c, false, jerr.Error(), codeArtifactEntryOutside, nil)
		return
	}
	old, rerr := os.ReadFile(abs)
	hadOld := rerr == nil
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		m.respCode(c, false, "读取现有"+spec.saveNoun+"失败: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}
	if werr := artifactWriteFileAtomic(abs, doc); werr != nil {
		m.respCode(c, false, "写"+spec.saveNoun+"失败: "+werr.Error(), codeArtifactBadRequest, nil)
		return
	}
	// 回滚 = 恢复旧字节；本来没有这个文件时**删掉**它 —— 留着一个没发布过的文档，
	// 下一次 publish（Agent 或用户）会把它一起带进版本，失败就变成了静默的副作用。
	rollback := func() {
		if hadOld {
			_ = artifactWriteFileAtomic(abs, old)
			return
		}
		_ = os.Remove(abs)
	}

	// 闭包与 artifact_cmd_publish 同一实现：非 design 只收入口所在目录（文档的根就是
	// 入口的父目录，文档与同目录的静态资源一起进这一版）。
	files, closure, cerr := artifacts.CollectClosure(root, a.Entry, a.Type)
	if cerr != nil {
		rollback()
		switch {
		case errors.Is(cerr, artifacts.ErrClosureTooLarge):
			m.respCode(c, false, "产物超出上限: "+cerr.Error(), codeArtifactTooLarge, nil)
		case errors.Is(cerr, artifacts.ErrEntryMissing):
			m.respCode(c, false, "入口所在目录没有可发布的文件", codeArtifactEntryMissing, nil)
		default:
			m.respCode(c, false, "读取入口目录失败: "+cerr.Error(), codeArtifactBadRequest, nil)
		}
		return
	}
	// Title 沿用已有产物的标题：保存文档不是"重命名"，一次保存顺手清掉用户改过的标题
	// 会让管理页的卡片变回文件名。
	pubArt, ver, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      a.Entry,
		Type:       a.Type,
		Title:      a.Title,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser, // IPC 命令 = 用户在编辑器里点的"保存"
	}, closure.Root)
	if perr != nil {
		rollback()
		artifactRespErr(c, m, perr)
		return
	}
	// 已打开的预览要跟着换内容（§10.2：SSE 只有 reload/beat）；没人打开过时不顺手起监听。
	if h := m.previewHostIfAny(ws); h != nil {
		h.Reload(pubArt.ID)
	}
	sessionID := strings.TrimSpace(str(c.Payload, "session_id"))
	m.rememberPublishedArtifact(ws, sessionID, pubArt.ID, pubArt.Latest)
	// 与 publish 同一条事件：其他窗口的产物卡片据此刷新版本号/未读点。session_id 可空
	// （保存不一定要绑定会话），形状保持一致，前端只认 artifact_id/version。
	m.out.writeLine(map[string]any{
		"event_type":  "artifact_published",
		"workspace":   ws,
		"session_id":  sessionID,
		"artifact_id": string(pubArt.ID),
		"version":     pubArt.Latest,
	})
	data := map[string]any{
		"ok":        true,
		"version":   pubArt.Latest,
		"versionId": ver.VersionID,
		"entry":     pubArt.Entry,
	}
	for k, v := range extra {
		data[k] = v
	}
	m.resp(c, true, "", data)
}

// artifactDocBytes 把 payload 里的文档字段归一成字节。
//
// 四种形状都收：stdin 主循环用标准 json.Unmarshal（map[string]any），测试/内部调用
// 可以直接给 json.RawMessage 或 []byte（避免测试里手搓 map 丢掉键序）。
//
// 注意 map → bytes 是**重新编码**：键按字典序排列，数字按 float64 打印（1.0 → 1、
// 超过 2^53 的整数会丢精度 —— 坐标不是那种数）。这没问题：保存的语义就是"把这份文档
// 写成我们自己的字节"；而读取路径（get）返回的是版本里的原样字节，不做任何重编码。
func artifactDocBytes(v any, spec artifactDocCommand) ([]byte, error) {
	switch t := v.(type) {
	case nil:
		return nil, errors.New(spec.payloadKey + " 为空（必须是" + spec.docDesc + "）")
	case map[string]any:
		b, err := json.Marshal(t)
		if err != nil {
			return nil, fmt.Errorf(spec.payloadKey+" 序列化失败: %w", err)
		}
		return b, nil
	case json.RawMessage:
		return t, nil
	case []byte:
		return t, nil
	}
	return nil, fmt.Errorf(spec.payloadKey+" 必须是 JSON 对象（收到 %T）", v)
}
