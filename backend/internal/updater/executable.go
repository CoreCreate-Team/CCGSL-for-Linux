package updater

import (
	"debug/elf"
	"fmt"
	"os"
	"runtime"
)

// A matching checksum authenticates bytes, not their OS or CPU. Inspect the ELF
// before moving the current executable, so a wrong release keeps a working app.
func validateLinuxExecutable(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("不是完整的 Linux ELF 可执行文件: %w", err)
	}
	defer f.Close()
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	machines := map[string]elf.Machine{
		"amd64": elf.EM_X86_64, "386": elf.EM_386, "arm64": elf.EM_AARCH64,
		"arm": elf.EM_ARM, "riscv64": elf.EM_RISCV, "ppc64": elf.EM_PPC64,
		"ppc64le": elf.EM_PPC64, "s390x": elf.EM_S390, "loong64": elf.EM_LOONGARCH,
		"mips": elf.EM_MIPS, "mipsle": elf.EM_MIPS, "mips64": elf.EM_MIPS, "mips64le": elf.EM_MIPS,
	}
	machine, ok := machines[runtime.GOARCH]
	if !ok || f.Machine != machine {
		return fmt.Errorf("程序架构 %s 与当前 linux/%s 不兼容", f.Machine, runtime.GOARCH)
	}
	class := elf.ELFCLASS64
	switch runtime.GOARCH {
	case "386", "arm", "mips", "mipsle":
		class = elf.ELFCLASS32
	}
	data := elf.ELFDATA2LSB
	switch runtime.GOARCH {
	case "ppc64", "s390x", "mips", "mips64":
		data = elf.ELFDATA2MSB
	}
	if f.Class != class || f.Data != data || (f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN) {
		return fmt.Errorf("ELF 格式与当前 linux/%s 不兼容", runtime.GOARCH)
	}
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && (p.Filesz > p.Memsz || p.Off > uint64(info.Size()) || p.Filesz > uint64(info.Size())-p.Off) {
			return fmt.Errorf("ELF 程序段不完整")
		}
	}
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && p.Flags&elf.PF_X != 0 && f.Entry >= p.Vaddr && f.Entry-p.Vaddr < p.Filesz {
			return nil
		}
	}
	return fmt.Errorf("ELF 缺少有效的可执行入口")
}
