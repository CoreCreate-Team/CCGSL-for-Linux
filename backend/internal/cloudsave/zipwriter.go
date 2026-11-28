package cloudsave

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 确定性 zip(桌面端 core/CCGSLZipUtils.cpp:452-700 的 zipDirectoryEx):
//
//	压缩   = deflate + **默认压缩级**(Z_DEFAULT_COMPRESSION 对齐;级数在 writeZipTo 里显式钉住)
//	条目名 = UTF-8、正斜杠、带「通用位标记 11」(kZipUtf8NameFlag = 0x800)
//	条目序 = **规范序**:先收齐全部条目(目录内容 + 内存额外条目),按相对路径升序排序再写
//	时间戳 = **固定 DOS 时间**(1980-01-01 00:00:00,低 16 位时间 = 0)
//	加密   = 无(整包明文 zip;不能放的敏感值由"剥离 + 闸门"处理)
//	链接   = **不跟随**符号链接
//
// 为什么要这么较真(桌面端为此付过三次真实代价,见 core/CCGSLZipUtils.cpp:520-600):
//   - 第 12 次构建:owner.json 的 createdAtMs 让"同一份备份内容"两次打包字节不同
//     ⇒ 续传时服务端 400 size_mismatch;
//   - 第 14 次构建:minizip 在 zipfi==NULL 时写 time(NULL) ⇒ 跨过 DOS 时间的 2 秒栅格
//     就字节不同(实测 6 次里 1 次);
//   - 顺序:recursive_directory_iterator 的顺序 = 文件系统枚举顺序(NTFS 不保证稳定)。
//
// Go 侧的**具体做法与理由**(§8 点名"Go 的 archive/zip 写的是真实 modtime"):
//   ● `FileHeader.Modified` 保持**零值**,同时**显式**设置 `ModifiedDate = FixedDOSDate`
//     (0x21 = 1980-01-01)与 `ModifiedTime = FixedDOSTime` (0)。两者缺一不可:
//     - 只把 Modified 置零而不设 DOS 字段 ⇒ Go 用 `timeToMsDosTime(zeroTime)` 算出一个
//       **垃圾日期**(零值时间是公元 1 年,年份差会绕回 uint16),不是 1980-01-01;
//     - 把 Modified 设成 1980-01-01 也可以得到正确 DOS 日期,但 Go 会**额外**往
//       extra field 里写一段 "extended timestamp" (UT, 9 字节, `fh.Modified.Unix()`),
//       而 minizip 的写法(`fixedDate.dosDate = 0x210000`)不写 extra field ——
//       选前者会平白多 9 字节/条目,与桌面包的布局差得更远。
//   ● `Flags` 里**预先**置上 0x800:Go 只在"名字需要多字节 UTF-8"时才置这一位,
//     而桌面端对**每一条**都带这个标记(kZipUtf8NameFlag);预置即可让纯 ASCII 条目
//     也带上它(CreateHeader 只在 NonUTF8=true 时清除)。
//
// 代价(明确写出来):Go 的 flate 与 zlib 的 deflate 实现不同 ⇒ 本包与桌面端的
// **条目标志 / 时间戳 / 顺序 / 清单**逐条对齐,但**压缩后的字节流不逐字节相同**;
// 判据是"同一份输入两次打包逐字节相同"(自洽的确定性),不是跨语言字节相等。

// 固定 DOS 时间(1980-01-01 00:00:00):低 16 位时间是 0。
// 与桌面端 `fixedDate.dosDate = 0x210000`(core/CCGSLZipUtils.cpp:599)对应。
const (
	// FixedDOSDate = (1980-1980)<<9 | 1<<5 | 1 = 0x21。写进条目头的日期字段。
	FixedDOSDate uint16 = 0x21
	// FixedDOSTime = 0(00:00:00,2 秒粒度的秒字段 = 0)。
	FixedDOSTime uint16 = 0
	// UTF8NameFlag 是 zip 通用位标记 11:条目名是 UTF-8。
	UTF8NameFlag uint16 = 0x800
)

// ExtraEntry 是一条**内存里**的额外条目(包内清单走这条路,不读文件、不带墙钟)。
type ExtraEntry struct {
	Name string
	Data []byte
}

// MemoryEntry 是一条完全在内存里的条目(自测与清单注入用)。
type MemoryEntry struct {
	Name  string
	Data  []byte
	IsDir bool
}

type zipItem struct {
	name  string // 相对路径(正斜杠,**不带**尾随 '/')
	abs   string // 空 = 内存条目
	data  []byte
	isDir bool
}

// WriteZip 把 payloadDir 的整棵子树打成确定性 zip,并把 extra 条目**合并进同一次排序**
// (它们与目录内容一视同仁:重名 ⇒ 响亮失败,绝不静默丢一个)。
//
// payloadDir 必须是**不含 owner.json 的 payload 子树**(见 StageLayout):
// staging 根上的 owner.json 带 pid/墙钟,进了包就毁掉"同输入同字节"。
func WriteZip(payloadDir, destZip string, extra []ExtraEntry) error {
	st, err := os.Stat(payloadDir)
	if err != nil {
		return fmt.Errorf("zip source not found: %s", payloadDir)
	}
	if !st.IsDir() {
		return fmt.Errorf("zip source is not a directory: %s", payloadDir)
	}
	items, err := collectZipItems(payloadDir)
	if err != nil {
		return err
	}
	items = append(items, extraItems(extra)...)
	items, err = canonOrder(items)
	if err != nil {
		return err
	}
	return writeZipFile(destZip, items)
}

// WriteZipBytes 与 WriteZip 同语义,但内容全在内存里并直接返回字节
// (确定性判据与清单合并的自测走它,不必落盘)。
func WriteZipBytes(entries []MemoryEntry, extra []ExtraEntry) ([]byte, error) {
	items := make([]zipItem, 0, len(entries)+len(extra))
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name, "/")
		if name == "" {
			return nil, fmt.Errorf("zip entry name empty")
		}
		items = append(items, zipItem{name: name, data: e.Data, isDir: e.IsDir})
	}
	items = append(items, extraItems(extra)...)
	items, err := canonOrder(items)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeZipTo(&buf, items); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func extraItems(extra []ExtraEntry) []zipItem {
	out := make([]zipItem, 0, len(extra))
	for _, ex := range extra {
		out = append(out, zipItem{name: ex.Name, data: ex.Data})
	}
	return out
}

// canonOrder 校验名字并做出**规范序**(按相对路径的字节序升序)。
// 校验失败/重名 ⇒ 响亮失败(桌面端 zipDirectoryEx 的 "ok = false" 分支;
// 丢的若是包内清单,恢复侧就再也读不到"这包属于哪台机器")。
func canonOrder(items []zipItem) ([]zipItem, error) {
	for _, it := range items {
		if err := validateEntryName(it.name); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].name < items[j].name })
	for i := 1; i < len(items); i++ {
		if items[i].name == items[i-1].name {
			return nil, fmt.Errorf("zip failed: duplicate entry name: %s", items[i].name)
		}
	}
	return items, nil
}

func validateEntryName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("zip failed: empty entry name")
	case strings.HasPrefix(name, "/"), strings.HasPrefix(name, `\`):
		return fmt.Errorf("zip failed: absolute entry name: %s", name)
	case strings.Contains(name, ".."):
		return fmt.Errorf("zip failed: entry name contains '..': %s", name)
	case strings.HasSuffix(name, "/"):
		return fmt.Errorf("zip failed: entry name ends with '/': %s", name)
	}
	return nil
}

// collectZipItems 递归收集一个目录下的条目(目录自己也占一个条目,排在其子项之前)。
// **不跟随符号链接**(与收集器同一条纪律,双保险:payload 里本不该有链接)。
func collectZipItems(root string) ([]zipItem, error) {
	var items []zipItem
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("zip walk failed: %v", err)
		}
		if path == root {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil // 不跟随链接:避免自指/越界
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return fmt.Errorf("zip relative path failed: %v", rerr)
		}
		name := filepath.ToSlash(rel)
		if name == "" {
			return nil
		}
		if d.IsDir() {
			items = append(items, zipItem{name: name, abs: path, isDir: true})
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // 设备/FIFO/套接字不是可打包的条目
		}
		items = append(items, zipItem{name: name, abs: path})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

func writeZipFile(destZip string, items []zipItem) error {
	f, err := os.Create(destZip)
	if err != nil {
		return err
	}
	werr := writeZipTo(f, items)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func writeZipTo(w io.Writer, items []zipItem) error {
	zw := zip.NewWriter(w)
	// **显式**钉住 deflate 级(不让 Go 的内部默认值决定包内字节):
	//   - 桌面端用 Z_DEFAULT_COMPRESSION(zlib 的默认级 = 6);
	//   - Go 的 archive/zip 内部默认是 flate level 5
	//     ($GOROOT/src/archive/zip/register.go:35)
	// 两者都是"各自的默认级",但数字不同;这里按 zlib 的默认级对齐,同时把级数写死 ——
	// 将来 Go 改了内部默认值也不会悄悄改变包内字节(确定性判据就不会"无缘无故"变红)。
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.DefaultCompression)
	})
	buf := make([]byte, 256*1024)
	for _, it := range items {
		hdr := &zip.FileHeader{
			// 固定 DOS 时间(见文件头注释:Modified 保持零值 + 显式 DOS 字段)。
			ModifiedDate: FixedDOSDate,
			ModifiedTime: FixedDOSTime,
			// 预置 UTF-8 名标记(桌面端对每一条都带 kZipUtf8NameFlag)。
			Flags: UTF8NameFlag,
		}
		name := it.name
		if it.isDir {
			name += "/" // 目录条目名带尾斜杠(排在其子项之前:'/' = 0x2F)
			hdr.Method = zip.Store
		} else {
			hdr.Method = zip.Deflate // 默认压缩级(flate.DefaultCompression)
		}
		hdr.Name = name
		entry, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		if it.isDir {
			continue
		}
		if it.abs == "" {
			if len(it.data) > 0 {
				if _, err := entry.Write(it.data); err != nil {
					return err
				}
			}
			continue
		}
		f, err := os.Open(it.abs)
		if err != nil {
			return fmt.Errorf("zip open failed: %v", err)
		}
		_, cerr := io.CopyBuffer(entry, f, buf)
		f.Close()
		if cerr != nil {
			return fmt.Errorf("zip write failed: %v", cerr)
		}
	}
	return zw.Close()
}

// ZipEntryNames 读回一个 zip 的条目名(恢复侧核对清单 vs 包内条目用;
// 目录条目带尾斜杠)。
func ZipEntryNames(zipPath string) ([]string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make([]string, 0, len(zr.File))
	for _, f := range zr.File {
		out = append(out, f.Name)
	}
	return out, nil
}
