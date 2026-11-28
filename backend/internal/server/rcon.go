package server

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// RCON 实现 Source RCON 协议(Minecraft 服务端 enable-rcon=true 时可用),
// 对应 Windows 版快捷终端的「自动 / RCON / 传统」三种指令传输方式。
const (
	rconTypeAuth         = 3
	rconTypeAuthResponse = 2
	rconTypeExec         = 2
	rconTypeResponse     = 0
)

type rconConfig struct {
	Enabled  bool
	Port     int
	Password string
}

// readRCONConfig 从服务器目录的 server.properties 读取 RCON 配置。
func readRCONConfig(dir string) rconConfig {
	cfg := rconConfig{Port: 25575}
	b, err := os.ReadFile(filepath.Join(dir, "server.properties"))
	if err != nil {
		return cfg
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "enable-rcon":
			cfg.Enabled = strings.EqualFold(strings.TrimSpace(v), "true")
		case "rcon.port":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				cfg.Port = n
			}
		case "rcon.password":
			cfg.Password = strings.TrimSpace(v)
		}
	}
	return cfg
}

func writeRCONPacket(conn net.Conn, id, typ int32, body string) error {
	buf := make([]byte, 0, 14+len(body))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(10+len(body)))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(id))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(typ))
	buf = append(buf, body...)
	buf = append(buf, 0, 0)
	_, err := conn.Write(buf)
	return err
}

func readRCONPacket(r *bufio.Reader) (id, typ int32, body string, err error) {
	var size int32
	if err = binary.Read(r, binary.LittleEndian, &size); err != nil {
		return
	}
	if size < 10 || size > 1<<20 {
		return 0, 0, "", fmt.Errorf("RCON 报文长度异常: %d", size)
	}
	payload := make([]byte, size)
	if _, err = readFull(r, payload); err != nil {
		return
	}
	id = int32(binary.LittleEndian.Uint32(payload[0:4]))
	typ = int32(binary.LittleEndian.Uint32(payload[4:8]))
	body = strings.TrimRight(string(payload[8:]), "\x00")
	return
}

func readFull(r *bufio.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// RCONExec 通过 RCON 执行一条指令并返回服务端回显。
func RCONExec(addr, password, command string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return "", fmt.Errorf("RCON 连接失败: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	r := bufio.NewReader(conn)
	if err := writeRCONPacket(conn, 1, rconTypeAuth, password); err != nil {
		return "", err
	}
	// 认证响应可能是空报文(response id 0)后才返回真正的认证结果。
	for i := 0; i < 3; i++ {
		id, _, _, err := readRCONPacket(r)
		if err != nil {
			return "", fmt.Errorf("RCON 认证失败: %w", err)
		}
		if id == -1 {
			return "", fmt.Errorf("RCON 认证失败:口令错误")
		}
		if id == 1 {
			break
		}
	}
	if err := writeRCONPacket(conn, 2, rconTypeExec, command); err != nil {
		return "", err
	}
	_, _, body, err := readRCONPacket(r)
	if err != nil {
		return "", err
	}
	return body, nil
}
