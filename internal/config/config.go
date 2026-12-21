// Package config reads config.toml (edited by people only) and projects.toml
// (written by the panel).
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"lpanel/internal/gate"
	"lpanel/internal/store"
)

// Panel holds config.toml. The panel never writes it after creating it, so no
// web session can loosen the limits set here.
type Panel struct {
	Web  Web  `toml:"web"`
	Gate Gate `toml:"gate"`
	Logs Logs `toml:"logs"`
}

// Gate configures the entry in front of projects with rolling updates.
type Gate struct {
	// TrustedProxies may tell the program the visitor's address and protocol
	// through X-Forwarded-For and X-Forwarded-Proto.
	TrustedProxies []string `toml:"trusted_proxies"`
}

type Web struct {
	Listen             string   `toml:"listen"`
	AllowRemoteChanges bool     `toml:"allow_remote_changes"`
	AllowIPs           []string `toml:"allow_ips"`
	SessionHours       int      `toml:"session_hours"`
	TLSCert            string   `toml:"tls_cert"`
	TLSKey             string   `toml:"tls_key"`

	prefixes []netip.Prefix
}

type Logs struct {
	MaxSizeMB  int `toml:"max_size_mb"`
	Keep       int `toml:"keep"`
	MaxTotalMB int `toml:"max_total_mb"`
}

const template = `# LPanel 配置。修改后重启面板生效，正在运行的项目不受影响。
# 这个文件只能在服务器上修改，网页不会改动它。

[web]
# 默认只允许本机访问。需要从其他电脑或手机访问时改成 "0.0.0.0:17880"。
listen = "127.0.0.1:17880"

# 是否允许远程新增项目、修改启动命令和上传新版本。
# 开启后，拿到面板密码就等于能在这台服务器上运行任意程序。
allow_remote_changes = false

# 允许访问的来源，留空不限制。例如 ["192.168.1.0/24", "10.8.0.3"]
allow_ips = []

# 登录有效期（小时）
session_hours = 168

# 填写证书和私钥的路径后启用 HTTPS
tls_cert = ""
tls_key = ""

[gate]
# 平滑更新的流量入口前面若还有 Nginx 等反向代理，在这里列出它的地址，
# 网站才能从 X-Forwarded-For 和 X-Forwarded-Proto 拿到访客的真实 IP 和协议。
# 其他来源带的这些头会被替换，防止伪造。填 [] 表示都不信任。
trusted_proxies = ["127.0.0.1", "::1"]

[logs]
# 面板收集的控制台输出：单个文件大小和保留份数
max_size_mb = 20
keep = 5
# 所有项目控制台日志的总大小（MB），0 不限。超出时从最旧的归档开始清理，不删除当前文件。
max_total_mb = 0
`

// Load reads dir/config.toml, creating it with defaults on first run.
func Load(dir string) (*Panel, error) {
	path := filepath.Join(dir, "config.toml")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := store.WriteFile(path, []byte(template), 0o644); err != nil {
			return nil, err
		}
	}
	p := &Panel{
		Web:  Web{Listen: "127.0.0.1:17880", SessionHours: 168},
		Gate: Gate{TrustedProxies: []string{"127.0.0.1", "::1"}},
		Logs: Logs{MaxSizeMB: 20, Keep: 5},
	}
	if err := decode(path, p); err != nil {
		return nil, err
	}
	if _, err := netip.ParseAddrPort(p.Web.Listen); err != nil {
		return nil, fmt.Errorf("config.toml：web.listen 格式应为 IP:端口，当前是 %q", p.Web.Listen)
	}
	if (p.Web.TLSCert == "") != (p.Web.TLSKey == "") {
		return nil, errors.New("config.toml：tls_cert 和 tls_key 必须同时填写")
	}
	if p.Web.SessionHours < 1 || p.Logs.MaxSizeMB < 1 || p.Logs.Keep < 1 {
		return nil, errors.New("config.toml：session_hours、max_size_mb 和 keep 都必须大于 0")
	}
	const maxMB = (1<<63 - 1) >> 20
	if p.Logs.MaxTotalMB < 0 || int64(p.Logs.MaxTotalMB) > maxMB || int64(p.Logs.MaxSizeMB) > maxMB {
		return nil, errors.New("config.toml：max_total_mb 不能为负数，max_size_mb 和 max_total_mb 不能超过可表示的文件大小")
	}
	if _, err := gate.ParseTrust(p.Gate.TrustedProxies); err != nil {
		return nil, fmt.Errorf("config.toml：trusted_proxies 中的 %w", err)
	}
	for _, s := range p.Web.AllowIPs {
		pre, err := netip.ParsePrefix(s)
		if err != nil {
			addr, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("config.toml：allow_ips 中的 %q 不是有效的 IP 或网段", s)
			}
			pre = netip.PrefixFrom(addr, addr.BitLen())
		}
		p.Web.prefixes = append(p.Web.prefixes, pre.Masked())
	}
	return p, nil
}

// Allowed reports whether addr may reach the panel. The machine itself always may.
func (w *Web) Allowed(addr netip.Addr) bool {
	addr = addr.Unmap()
	if len(w.prefixes) == 0 || addr.IsLoopback() {
		return true
	}
	for _, p := range w.prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// decode rejects unknown keys: a misspelled setting must not be ignored silently.
func decode(path string, v any) error {
	name := filepath.Base(path)
	md, err := toml.DecodeFile(path, v)
	if err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) {
			return fmt.Errorf("%s 第 %d 行有错误：%s", name, pe.Position.Line, pe.Message)
		}
		return fmt.Errorf("%s：%w", name, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		keys := make([]string, len(extra))
		for i, k := range extra {
			keys[i] = k.String()
		}
		return fmt.Errorf("%s 中有不认识的设置：%s", name, strings.Join(keys, "、"))
	}
	return nil
}
