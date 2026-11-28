package cloudsave

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// Digests 是一份字节的两个摘要。**必须两个都算**:sha256 是完整性契约
// (服务端 complete 校验),md5 是 123pan `file/create` 的 etag
// (桌面端 fileSha256AndMd5;**一趟遍历同时算**,B1 §3.6 / B2 §4.2)。
type Digests struct {
	SHA256 string `json:"sha256"`
	MD5    string `json:"md5"`
	Size   int64  `json:"sizeBytes"`
}

// FileDigests 一趟读完文件,同时算 sha256 与 md5(小写 hex)。
func FileDigests(path string) (Digests, error) {
	f, err := os.Open(path)
	if err != nil {
		return Digests{}, err
	}
	defer f.Close()
	return DigestsOfReader(f)
}

// DigestsOfReader 与 FileDigests 同语义(流式;不整包进内存)。
func DigestsOfReader(r io.Reader) (Digests, error) {
	var out Digests
	sh := sha256.New()
	mh := md5.New()
	w := io.MultiWriter(sh, mh) // 一趟遍历,两路摘要(io.MultiWriter 一次写两处)
	size, err := io.Copy(w, r)
	if err != nil {
		return Digests{}, err
	}
	out.Size = size
	out.SHA256, out.MD5 = hex.EncodeToString(sh.Sum(nil)), hex.EncodeToString(mh.Sum(nil))
	return out, nil
}

// DigestsOfBytes 是内存版本的便利入口(自测用)。
func DigestsOfBytes(data []byte) Digests {
	sh := sha256.Sum256(data)
	mh := md5.Sum(data)
	return Digests{
		SHA256: hex.EncodeToString(sh[:]),
		MD5:    hex.EncodeToString(mh[:]),
		Size:   int64(len(data)),
	}
}

// SHA256HexOfBytes 只算 sha256(计划指纹用;桌面端 sha256HexOfBytes)。
func SHA256HexOfBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
