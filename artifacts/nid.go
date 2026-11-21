package artifacts

// nid.go —— Design type 的 `data-nid` 注册表（D3-A Slice 0，§17.5）。
//
// 一句话：**同一元素跨版本保持同一个 id，删掉的 id 永不复用**。前者让"用户选中的
// 那个按钮"在第 5 次改稿之后还是同一个按钮；后者让"上一版引用了 n_ab12cd"这件事
// 永远不会突然指向一个新建的元素 —— 那是静默的错误引用，比 NID_NOT_FOUND 难查得多。
//
// 四条纪律（改这个文件前先读）：
//  1. **注册表是版本无关的**（`artifacts/<name>/nid.json`，§2）：版本库里的
//     `v<N>/nidmap.json` 是"某一版 nid→file:line:col 的投影"，按版本回看；注册表只记
//     "这个 id 还活着没有、属于哪个指纹、在哪个文件"，跨版本只有一份。两者混成一个文件
//     的话，"回看第 3 版的选区"会读到第 9 版的坐标。
//  2. **墓碑只加不减**：`Deleted` 一旦为 true，没有任何路径会把它写回 false（§17.5
//     第 4 条）。要"复活"一个被删元素的引用只能分配新 id，旧引用如实变成 NID_NOT_FOUND。
//  3. **文件 0600 / 目录 0700**：注册表里有整棵设计树的结构指纹，是宿主内部状态，
//     不是给人看的公开文件。
//  4. **临时文件 + rename**：崩溃后的读者看到的要么是旧版、要么是新版，没有半个 JSON。
//     不 fsync（与 store.go writeAtomic 同一条取舍，理由见那里）：丢的是"最近的可见性"，
//     不是"数据的正确性" —— 注册表丢了还能从 Latest 的 blob 重建（§3）。
//
// 纯函数边界：本文件不碰版本库、不碰 blob、不做 IO 之外的事。调用方（Slice 1 的
// PublishStamped）决定写序（§3：内存 stamp → 写注册表 → blob → …）。

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// nidSchema 注册表格式版本。0（缺字段）按 1 读：空文件与老文件是同一件事。
	nidSchema = 1
	// nidPrefix / nidDigits：`n_` + 6 位 base36（36^6 ≈ 2.2e9）。
	// 为什么是 6 位：单个产物千级元素时碰撞概率 ~1e-6，而 8 位会让每个属性长 2 字节，
	// 一页 2000 元素就是 4KB —— 属性长度是进版本哈希的。
	nidPrefix = "n_"
	nidDigits = 6
	// nidAlphabet base36（小写）。`validNID` 与 `newNID` 必须共用同一份字母表：
	// 各写一遍的话，改了字母表就会"生成的 id 校验不过"，表现为每次 publish 都重新分配。
	nidAlphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
)

// NIDRegistry 一份产物的 nid 注册表（`<ws>/.artifacts/<id>/nid.json`）。
//
// 为什么在版本库里而不是产物区（`artifacts/<name>/nid.json`）：注册表是**版本库的
// 元信息**（和 meta.json 同级），写进产物区会变成源码的一部分 —— 下一次发布把它当
// 页面文件收进版本，模型的 write_file 也会把它当"可以改的文件"。
//
// 键是 nid 本身而不是指纹：nid 是**唯一**的身份，指纹只是"我猜这个元素和上次那个是
// 同一个"的线索。反过来存（fp → nid）会让"同一指纹出现在两个文件里"互相覆盖。
type NIDRegistry struct {
	Schema int                  `json:"schema"`
	NIDs   map[string]NIDRecord `json:"nids"`
}

// NIDRecord 一条 nid 登记。
//
// First/Last 是**版本号**（不是时间）：First 首次出现的版本、Last 最近一次出现的版本。
// 为什么记版本而不是时间戳：排查"这个 id 是不是上一版才有的"时，用户手里的坐标就是
// 版本号；时间戳还得反查。
type NIDRecord struct {
	FP      string `json:"fp"`                // 指纹（§17.5：sha256(tag\0sorted(k=v)\0path)[:16]）
	File    string `json:"file"`              // 归属文件（发布时的工作区相对 posix 路径，与 manifest 键一致）
	First   int    `json:"first"`             // 首次出现的版本
	Last    int    `json:"last"`              // 最近出现的版本
	Deleted bool   `json:"deleted,omitempty"` // 墓碑：永不复活、永不复用
}

// NIDRef 一条「nid → 位置」引用（每版 `nidmap.json` 的值）。
//
// Line/Col 是**字节**行列（与 htmlutil.go 的 data-src 同口径，§14.1）：两种口径混用
// 会让"按 nid 跳到源码"落在错误的位置，而那种错误只在中日韩页面上出现。
type NIDRef struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
	Tag  string `json:"tag"`
}

// NIDMap 一版的 nid→位置 投影（`v<N>/nidmap.json`）。
type NIDMap map[string]NIDRef

// NewNIDRegistry 空注册表（Schema=1、NIDs 非 nil）。调用方必须自己持有一份再传给
// StampFiles：nil 注册表是错误，不是"帮我建一个" —— 静默建空的会让墓碑在一瞬间全部丢失。
func NewNIDRegistry() *NIDRegistry {
	return &NIDRegistry{Schema: nidSchema, NIDs: map[string]NIDRecord{}}
}

// ensure 把零值注册表补成可用状态（Schema=0 / NIDs=nil 都是合法的"空"）。
func (r *NIDRegistry) ensure() {
	if r.Schema == 0 {
		r.Schema = nidSchema
	}
	if r.NIDs == nil {
		r.NIDs = map[string]NIDRecord{}
	}
}

// validNID `^n_[0-9a-z]{6}$`。
//
// 手写而不是 regexp：这个函数在 stamping 的每个元素上跑一次（2000 元素 × 每次
// publish），而 regexp.MatchString 要过一遍引擎。
func validNID(s string) bool {
	if len(s) != len(nidPrefix)+nidDigits {
		return false
	}
	if !strings.HasPrefix(s, nidPrefix) {
		return false
	}
	for i := len(nidPrefix); i < len(s); i++ {
		if !isBase36(s[i]) {
			return false
		}
	}
	return true
}

// isBase36 单个 base36 字符（小写；大写不认 —— `n_ABC123` 与 `n_abc123` 若等价，
// 注册表就要按小写归一化，而源码里的写法是作者控制的，归一化等于偷偷改字节）。
func isBase36(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z')
}

// newNID 生成一个随机 nid（不查重；查重与重试在 allocate）。
//
// 拒绝采样而不是直接取模：252 = 7×36 是 256 以内最大的 36 的倍数，拒绝 `>= 252`
// 的字节后 `b%36` 就是无偏的。直接 `b%36` 会让前 4 个字母多出 1/256 的概率 ——
// 这个偏差不影响正确性，但"随机 id 有偏"是那种十年后被人发现然后怀疑一切的注释。
//
// crypto/rand 失败时 panic：调用方（allocate）没有可用的错误路径，而**退化到可预测
// 的 id** 会直接破坏"删掉的 id 永不复用"。宁可让这次 publish 失败。
func newNID() string {
	out := make([]byte, 0, len(nidPrefix)+nidDigits)
	out = append(out, nidPrefix...)
	var buf [8]byte
	for len(out) < len(nidPrefix)+nidDigits {
		if _, err := rand.Read(buf[:]); err != nil {
			panic("artifacts: crypto/rand unavailable: " + err.Error())
		}
		for _, b := range buf {
			if b >= 252 { // 见上：拒绝这 4 个值才无偏
				continue
			}
			out = append(out, nidAlphabet[b%36])
			if len(out) == len(nidPrefix)+nidDigits {
				break
			}
		}
	}
	return string(out)
}

// ReadNIDRegistry 读注册表；**文件不存在返回空注册表而不是错误**。
//
// 为什么缺失不是错误：首次 publish、以及"注册表被误删后从 Latest blob 重建"（§3）
// 都是正常路径。把缺失变成错误会让调用方在每个新产物上都要写一次 `errors.Is(…,
// fs.ErrNotExist)`，而漏写就是"新产物永远发布不了"。
//
// 但**损坏**是错误：半份 JSON 说明有人写过坏数据，静默当成空注册表会把墓碑全丢掉
// （旧引用可能复活），那是不可逆的语义损坏，必须让人看见。
func ReadNIDRegistry(path string) (*NIDRegistry, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return NewNIDRegistry(), nil
		}
		return nil, fmt.Errorf("artifacts: read nid registry %s: %w", path, err)
	}
	var reg NIDRegistry
	if err := json.Unmarshal(b, &reg); err != nil {
		return nil, fmt.Errorf("artifacts: parse nid registry %s: %w", path, err)
	}
	if reg.Schema == 0 {
		reg.Schema = nidSchema
	}
	if reg.Schema > nidSchema {
		// 更高版本可能有本进程读不懂的字段。当成 v1 读会**丢掉**那些字段，
		// 下一次写就把它们抹了 —— 宁可拒绝，让用户升级。
		return nil, fmt.Errorf("artifacts: nid registry %s has schema %d, this build understands %d", path, reg.Schema, nidSchema)
	}
	if reg.NIDs == nil {
		reg.NIDs = map[string]NIDRecord{}
	}
	return &reg, nil
}

// WriteNIDRegistry 原子写注册表（同目录临时文件 + rename，0600/0700）。
//
// 不改调用方的 reg（只在副本上补 Schema/NIDs）：写盘顺手把入参改掉，会让"内存里
// 已经分配、但还没决定要不要提交"的调用方拿到一个假的已提交状态。
func WriteNIDRegistry(path string, reg *NIDRegistry) error {
	if reg == nil {
		return errors.New("artifacts: WriteNIDRegistry needs a registry")
	}
	out := *reg
	if out.Schema == 0 {
		out.Schema = nidSchema
	}
	if out.NIDs == nil {
		out.NIDs = map[string]NIDRecord{}
	}
	// MarshalIndent + 排序：encoding/json 对 map 键排序输出，所以同一份注册表
	// 每次写出的字节完全相同 —— 注册表进 git、进 diff 时才是可读的。
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("artifacts: encode nid registry: %w", err)
	}
	b = append(b, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("artifacts: nid registry dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("artifacts: nid registry temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(tmpName) // rename 成功后已不存在，清理调用无害
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return fmt.Errorf("artifacts: write nid registry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("artifacts: close nid registry: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("artifacts: commit nid registry %s: %w", path, err)
	}
	return nil
}

// adopt 认领一个**源码里已经存在**的 `data-nid`（模型自己写的，或上一版 stamp 写的）。
//
// 返回值 ok=false 的三种情形，调用方都必须**保持源码字节不变**（只追加的纪律）：
//   - 格式非法（`n_ABC`、`foo`、7 位）—— 不是我们发的 id；
//   - 已墓碑化 —— 永不复活（§17.5 第 4 条），哪怕指纹一模一样；
//   - 已属于另一个文件 —— 跨画板复制粘贴带来的重号。抢过来会让 nidmap 里一个 nid
//     指向两个位置，画布选中"随机"落到其中一页。
//
// 未登记但合法的 id 直接收编（First=Last=version）：模型手写 `data-nid` 是允许的，
// 不收编的话下一次 stamp 会把它当"本次未出现"而墓碑化，第三次就变成一个死 id。
func (r *NIDRegistry) adopt(existing, fp, file string, version int) (NIDRef, bool) {
	if !validNID(existing) {
		return NIDRef{}, false
	}
	r.ensure()
	rec, ok := r.NIDs[existing]
	if !ok {
		r.NIDs[existing] = NIDRecord{FP: fp, File: file, First: version, Last: version}
		return NIDRef{File: file}, true
	}
	if rec.Deleted {
		return NIDRef{}, false
	}
	if rec.File != "" && rec.File != file {
		return NIDRef{}, false
	}
	// 指纹跟着实际元素走：模型手改 class 之后，这条记录描述的是**现在**这个元素。
	// 不更新的话，这个 id 会永远带着一个"上一版那个元素"的指纹，日后按指纹回查会串。
	rec.FP = fp
	rec.File = file
	rec.Last = version
	r.NIDs[existing] = rec
	return NIDRef{File: file}, true
}

// lookup 找一个可复用的 nid：未删除、指纹相同、**同一文件**。
//
// 为什么必须带 file：指纹里的结构路径（`div[0]/p[1]`）只在**一份文档内**唯一，两块
// 结构相同的画板会算出同一个指纹。不带 file 就会让第二块画板复用第一块的 nid，
// 于是同一个 nid 出现在两个文件里 —— 选区引用立刻失去意义。
//
// 同一 (fp,file) 有多条记录时取**字典序最小**的一条：map 迭代顺序是随机的，不排序
// 就会"同一份输入两次 publish 得到不同字节"，而版本库的幂等判据正是字节哈希。
func (r *NIDRegistry) lookup(fp, file string) (string, bool) {
	// 不排序整张表：lookup 是每个元素一次的热路径（2000 元素 × 2000 条记录），
	// 每次 sort.Strings 会把一次 publish 推到秒级。只保留"字典序最小"的候选即可 ——
	// map 迭代顺序随机，但最小值唯一，输出仍然确定。
	best := ""
	for k, rec := range r.NIDs {
		if rec.Deleted || rec.FP != fp || rec.File != file {
			continue
		}
		if best == "" || k < best {
			best = k
		}
	}
	return best, best != ""
}

// allocate 分配一个新 nid 并登记（调用方已确认 lookup 未命中）。
//
// 碰撞重试在这里而不是 newNID 里：只有注册表知道哪些 id 已经用过 —— **包括墓碑**，
// 这正是"删掉的 id 永不复用"的实现点。36^6 空间 + 千级 id，重试几乎不会发生。
func (r *NIDRegistry) allocate(fp, file string, version int) string {
	r.ensure()
	for {
		nid := newNID()
		if _, taken := r.NIDs[nid]; taken {
			continue
		}
		r.NIDs[nid] = NIDRecord{FP: fp, File: file, First: version, Last: version}
		return nid
	}
}

// tombstoneFile 把「属于 file、但本次没出现」的 nid 标记为已删除，返回标记条数。
//
// 只对**真正被 stamp 过**的文件调用（stamp.go 里跳过的文件不调）：跳过意味着"我没看
// 内容"，而"没看见"不等于"被删了"。一次超限跳级就把整块画板的 nid 全墓碑化，是不可
// 逆的数据损失 —— 那些 id 永远不会再被分配。
//
// version 用来挡"用旧版本重放"：`version < rec.Last` 说明这条记录在更新的版本里还
// 出现过，拿一份旧快照来墓碑它会删掉活着的身份。
func (r *NIDRegistry) tombstoneFile(file string, seen map[string]bool, version int) int {
	n := 0
	for nid, rec := range r.NIDs {
		if rec.Deleted || rec.File != file || seen[nid] {
			continue
		}
		if version < rec.Last {
			continue
		}
		rec.Deleted = true
		r.NIDs[nid] = rec
		n++
	}
	return n
}
