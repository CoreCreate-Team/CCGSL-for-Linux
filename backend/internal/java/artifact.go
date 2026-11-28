package java

import (
	"archive/zip"
	"encoding/binary"
	"io"
	"path/filepath"
	"regexp"
	"strings"
)

// ExecutableJarMinimum reads the executable main class's Java lower bound.
// A launcher can still load dependencies that require a newer Java at runtime.
// Missing, ambiguous and unreadable metadata provide no lower bound.
func ExecutableJarMinimum(path string) int {
	if !strings.EqualFold(filepath.Ext(path), ".jar") {
		return 0
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		return 0
	}
	defer z.Close()
	manifest := uniqueJarEntry(z.File, "META-INF/MANIFEST.MF", 64<<10)
	if manifest == nil {
		return 0
	}
	r, err := manifest.Open()
	if err != nil {
		return 0
	}
	body, err := io.ReadAll(io.LimitReader(r, 64<<10+1))
	r.Close()
	if err != nil || len(body) > 64<<10 {
		return 0
	}
	entry := manifestMainClass(string(body))
	if entry == "" {
		return 0
	}
	return jarClassMinimum(z.File, entry)
}

// JarClassMinimum reads a known class entry without invoking the JAR.
func JarClassMinimum(path, entry string) int {
	z, err := zip.OpenReader(path)
	if err != nil {
		return 0
	}
	defer z.Close()
	return jarClassMinimum(z.File, entry)
}

func jarClassMinimum(files []*zip.File, entry string) int {
	class := uniqueJarEntry(files, entry, 1<<20)
	if class == nil {
		return 0
	}
	r, err := class.Open()
	if err != nil {
		return 0
	}
	defer r.Close()
	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || binary.BigEndian.Uint32(header[:4]) != 0xcafebabe {
		return 0
	}
	major := int(binary.BigEndian.Uint16(header[6:]))
	if major < 45 || major > 100 {
		return 0
	}
	return major - 44
}

func uniqueJarEntry(files []*zip.File, name string, limit uint64) *zip.File {
	var entry *zip.File
	for _, f := range files {
		if f.Name != name {
			continue
		}
		if entry != nil || !f.Mode().IsRegular() || f.UncompressedSize64 > limit {
			return nil
		}
		entry = f
	}
	return entry
}

var javaMainClass = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*(\.[A-Za-z_$][A-Za-z0-9_$]*)*$`)

func manifestMainClass(manifest string) string {
	var key, value, main string
	seenMain := false
	for line := range strings.SplitSeq(manifest, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, " ") {
			if key == "" {
				return ""
			}
			if strings.EqualFold(key, "Main-Class") {
				if len(value)+len(line)-1 > 512 {
					return ""
				}
				value += line[1:]
			}
			continue
		}
		if strings.EqualFold(key, "Main-Class") {
			if seenMain {
				return ""
			}
			main, seenMain = value, true
		}
		key = ""
		if line == "" {
			break
		}
		var ok bool
		key, value, ok = strings.Cut(line, ": ")
		if !ok || key == "" {
			return ""
		}
	}
	if strings.EqualFold(key, "Main-Class") {
		if seenMain {
			return ""
		}
		main = value
	}
	if len(main) > 512 || !javaMainClass.MatchString(main) {
		return ""
	}
	return strings.ReplaceAll(main, ".", "/") + ".class"
}
