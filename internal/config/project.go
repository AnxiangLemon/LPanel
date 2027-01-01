package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"lpanel/internal/store"
)

const (
	Watch  = "watch"  // look only
	Manual = "manual" // start and stop by hand
	Guard  = "guard"  // restart when it exits unexpectedly
)

type Project struct {
	ID          string            `toml:"id" json:"id"`
	Name        string            `toml:"name" json:"name"`
	Mode        string            `toml:"mode" json:"mode"`
	Exe         string            `toml:"exe,omitempty" json:"exe"`
	Workdir     string            `toml:"workdir,omitempty" json:"workdir"`
	Args        []string          `toml:"args,omitempty" json:"args"`
	ArgsIfSaved []string          `toml:"args_if_saved,omitempty" json:"args_if_saved"`
	Port        int               `toml:"port,omitempty" json:"port"`
	AutoStart   bool              `toml:"auto_start,omitempty" json:"auto_start"`
	WaitFor     []string          `toml:"wait_for,omitempty" json:"wait_for"`
	Env         map[string]string `toml:"env,omitempty" json:"env"`
	Health      Health            `toml:"health,omitempty" json:"health"`
	Stop        Stop              `toml:"stop,omitempty" json:"stop"`
	Logs        ProjectLogs       `toml:"logs,omitempty" json:"logs"`
	Update      Update            `toml:"update,omitempty" json:"update"`
	Linux       Linux             `toml:"linux,omitempty" json:"linux,omitzero"`
}

type Linux struct {
	User  string `toml:"user,omitempty" json:"user,omitempty"`
	Group string `toml:"group,omitempty" json:"group,omitempty"`
}

type Health struct {
	Type     string `toml:"type,omitempty" json:"type"` // "", tcp, http
	Addr     string `toml:"addr,omitempty" json:"addr"` // default 127.0.0.1:{{port}}
	Path     string `toml:"path,omitempty" json:"path"`
	Status   int    `toml:"status,omitempty" json:"status"`
	Body     string `toml:"body,omitempty" json:"body"` // regexp; group 1 must match between versions
	Interval int    `toml:"interval,omitempty" json:"interval"`
	Timeout  int    `toml:"timeout,omitempty" json:"timeout"`
}

type Stop struct {
	Method  string `toml:"method,omitempty" json:"method"` // signal, file
	File    string `toml:"file,omitempty" json:"file"`
	Timeout int    `toml:"timeout,omitempty" json:"timeout"`
}

type ProjectLogs struct {
	Discard bool     `toml:"discard,omitempty" json:"discard"` // do not collect console output
	Files   []string `toml:"files,omitempty" json:"files"`     // read-only globs
}

type Update struct {
	Enabled       bool     `toml:"enabled,omitempty" json:"enabled"`             // smooth switching; direct restart is the default
	SyncExe       bool     `toml:"sync_exe,omitempty" json:"sync_exe,omitempty"` // mirror the serving program to the original path
	Slots         []int    `toml:"slots,omitempty" json:"slots"`
	Public        bool     `toml:"public,omitempty" json:"public"`
	Block         []string `toml:"block,omitempty" json:"block"`
	RequiredFiles []string `toml:"required_files,omitempty" json:"required_files,omitempty"`
	Keep          int      `toml:"keep,omitempty" json:"keep"`
	StartTimeout  int      `toml:"start_timeout,omitempty" json:"start_timeout"`
	DrainTimeout  int      `toml:"drain_timeout,omitempty" json:"drain_timeout"`
}

// Listen is the fixed address clients use when the gate fronts the project.
func (p *Project) Listen() string {
	if p.Update.Public {
		return ":" + strconv.Itoa(p.Port)
	}
	return "127.0.0.1:" + strconv.Itoa(p.Port)
}

var (
	idRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	varRe = regexp.MustCompile(`\{\{([^{}]*)\}\}`)

	startVars = []string{"port", "deploy_id", "slot", "release_dir"}
	lateVars  = append([]string{"pid"}, startVars...)
	savedVars = append([]string{"saved"}, startVars...)
)

// Expand fills in {{name}} placeholders.
func Expand(s string, vars map[string]string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := vars[m[2:len(m)-2]]; ok {
			return v
		}
		return m
	})
}

func checkVars(field, s string, allowed []string) error {
	for _, m := range varRe.FindAllStringSubmatch(s, -1) {
		if !slices.Contains(allowed, m[1]) {
			return fmt.Errorf("%s 不能使用占位符 {{%s}}", field, m[1])
		}
	}
	return nil
}

// Normalize fills defaults and drops blanks left by the form.
func (p *Project) Normalize() {
	p.Name = strings.TrimSpace(p.Name)
	p.Exe, p.Workdir = trimPath(p.Exe), trimPath(p.Workdir)
	if p.Workdir == "" && p.Exe != "" {
		p.Workdir = filepath.Dir(p.Exe)
	}
	p.WaitFor, p.Logs.Files = compact(p.WaitFor), compact(p.Logs.Files)
	p.Update.Block = compact(p.Update.Block)
	p.Update.RequiredFiles = compact(p.Update.RequiredFiles)
	for i, path := range p.Update.RequiredFiles {
		p.Update.RequiredFiles[i] = strings.ReplaceAll(path, `\`, "/")
	}
	p.Linux.User, p.Linux.Group = strings.TrimSpace(p.Linux.User), strings.TrimSpace(p.Linux.Group)
	if len(p.Args) == 0 {
		p.Args = nil
	}
	if len(p.ArgsIfSaved) == 0 {
		p.ArgsIfSaved = nil
	}
	if len(p.Env) == 0 {
		p.Env = nil
	}
	if p.Health.Type != "" {
		p.Health.Interval = or(p.Health.Interval, 10)
		p.Health.Timeout = or(p.Health.Timeout, 3)
	}
	if p.Health.Type == "http" {
		p.Health.Status = or(p.Health.Status, 200)
		if p.Health.Path == "" {
			p.Health.Path = "/"
		}
	}
	if p.Mode == Watch {
		// A watched program is never started, so launch settings have no meaning.
		p.Exe, p.Workdir, p.Args, p.ArgsIfSaved, p.Env, p.WaitFor = "", "", nil, nil, nil, nil
		p.AutoStart, p.Stop, p.Update, p.Logs.Discard = false, Stop{}, Update{}, false
		p.Linux = Linux{}
		return
	}
	if p.Stop.Method == "" {
		p.Stop.Method = "signal"
	}
	p.Stop.Timeout = or(p.Stop.Timeout, 30)
	p.Update.Keep = or(p.Update.Keep, 3)
	p.Update.StartTimeout = or(p.Update.StartTimeout, 60)
	if p.Update.Enabled {
		p.Update.DrainTimeout = or(p.Update.DrainTimeout, 30)
	} else {
		p.Update.SyncExe = false
	}
}

// Validate checks a normalized project and names the field to fix.
func (p *Project) Validate() error {
	switch {
	case !idRe.MatchString(p.ID):
		return errors.New("项目 ID 只能包含小写字母、数字和连字符，最长 32 位")
	case p.Name == "" || len([]rune(p.Name)) > 60:
		return errors.New("请填写名称，最长 60 个字")
	case !slices.Contains([]string{Watch, Manual, Guard}, p.Mode):
		return errors.New("管理模式无效")
	case p.Port < 0 || p.Port > 65535:
		return errors.New("端口应在 1 到 65535 之间")
	case !slices.Contains([]string{"", "tcp", "http"}, p.Health.Type):
		return errors.New("健康检查方式无效")
	case p.Health.Type != "" && p.Port == 0 && p.Health.Addr == "":
		return errors.New("启用健康检查时请填写端口")
	case p.Health.Type == "http" && !strings.HasPrefix(p.Health.Path, "/"):
		return errors.New("健康检查的路径应以 / 开头")
	case p.Health.Interval < 0 || p.Health.Timeout < 0 || p.Health.Timeout > 60:
		return errors.New("健康检查的间隔或超时无效")
	}
	if err := checkVars("健康检查地址", p.Health.Addr, startVars); err != nil {
		return err
	}
	if err := checkVars("响应内容规则", p.Health.Body, lateVars); err != nil {
		return err
	}
	if _, err := p.BodyRe(map[string]string{"pid": "1", "port": "1", "deploy_id": "a", "slot": "0", "release_dir": "r"}); err != nil {
		return fmt.Errorf("响应内容规则不是有效的正则表达式：%v", err)
	}
	for _, f := range p.Logs.Files {
		if !filepath.IsAbs(f) {
			return fmt.Errorf("日志文件请填写完整路径：%s", f)
		}
		if _, err := filepath.Match(f, ""); err != nil {
			return fmt.Errorf("日志文件路径无效：%s", f)
		}
	}
	if p.Mode == Watch {
		if p.Port == 0 && p.Health.Addr == "" {
			return errors.New("仅监控的项目请填写端口")
		}
		return nil
	}
	return p.validateLaunch()
}

func (p *Project) validateLaunch() error {
	if !filepath.IsAbs(p.Exe) {
		return errors.New("可执行文件请填写完整路径")
	}
	if !filepath.IsAbs(p.Workdir) {
		return errors.New("工作目录请填写完整路径")
	}
	if p.Linux != (Linux{}) {
		switch {
		case runtime.GOOS != "linux":
			return errors.New("Linux 运行用户和运行组仅适用于 Linux 服务器")
		case p.Linux.User == "":
			return errors.New("Linux 运行组需要同时指定运行用户")
		case strings.ContainsAny(p.Linux.User, ":/\x00\r\n"):
			return errors.New("Linux 运行用户无效")
		case strings.ContainsAny(p.Linux.Group, ":/\x00\r\n"):
			return errors.New("Linux 运行组无效")
		}
	}
	for _, a := range p.Args {
		if err := checkVars("启动参数", a, startVars); err != nil {
			return err
		}
	}
	for _, a := range p.ArgsIfSaved {
		if err := checkVars("附加参数", a, savedVars); err != nil {
			return err
		}
	}
	for k, v := range p.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return fmt.Errorf("环境变量名称无效：%q", k)
		}
		if err := checkVars("环境变量 "+k, v, startVars); err != nil {
			return err
		}
	}
	for _, w := range p.WaitFor {
		if _, _, err := net.SplitHostPort(w); err != nil {
			return fmt.Errorf("启动前等待的地址应为 主机:端口，当前是 %q", w)
		}
	}
	switch p.Stop.Method {
	case "signal":
	case "file":
		if err := checkVars("停止文件", p.Stop.File, lateVars); err != nil {
			return err
		}
		if !strings.HasPrefix(p.Stop.File, "{{release_dir}}") && !filepath.IsAbs(p.Stop.File) {
			return errors.New("停止文件请填写完整路径，或以 {{release_dir}} 开头")
		}
	default:
		return errors.New("停止方式无效")
	}
	if p.Stop.Timeout < 1 || p.Stop.Timeout > 3600 {
		return errors.New("停止等待时间应在 1 到 3600 秒之间")
	}
	u := p.Update
	if err := u.ValidateRelease(); err != nil {
		return err
	}
	if !u.Enabled {
		return nil
	}
	switch {
	case p.Port == 0:
		return errors.New("启用平滑更新时请填写对外端口")
	case len(u.Slots) != 2 || u.Slots[0] == u.Slots[1]:
		return errors.New("平滑更新需要两个不同的内部端口")
	case slices.Contains(u.Slots, p.Port):
		return errors.New("内部端口不能和对外端口相同")
	case slices.ContainsFunc(u.Slots, func(n int) bool { return n < 1 || n > 65535 }):
		return errors.New("内部端口应在 1 到 65535 之间")
	case u.DrainTimeout < 1 || u.DrainTimeout > 3600:
		return errors.New("排空超时应在 1 到 3600 秒之间")
	case !p.usesPort():
		return errors.New("平滑更新会给新旧两版分配不同的端口，请在启动参数或环境变量中使用 {{port}}")
	}
	for _, b := range u.Block {
		if !strings.HasPrefix(b, "/") {
			return fmt.Errorf("禁止外部访问的路径应以 / 开头：%s", b)
		}
	}
	return nil
}

// ValidateRelease checks the settings used by both deployment strategies.
func (u Update) ValidateRelease() error {
	if u.Keep < 1 || u.Keep > 50 {
		return errors.New("保留版本数应在 1 到 50 之间")
	}
	if u.StartTimeout < 1 || u.StartTimeout > 3600 {
		return errors.New("启动超时应在 1 到 3600 秒之间")
	}
	if len(u.RequiredFiles) > 64 {
		return errors.New("必需文件最多可填写 64 个")
	}
	for _, path := range u.RequiredFiles {
		if path == "." || !fs.ValidPath(path) || !filepath.IsLocal(path) ||
			strings.ContainsAny(path, ":\x00") || strings.Contains(path, "{{") {
			return fmt.Errorf("必需文件请填写版本目录内的相对路径，不能包含占位符或 ..：%s", path)
		}
	}
	return nil
}

func (p *Project) usesPort() bool {
	const v = "{{port}}"
	for _, a := range p.Args {
		if strings.Contains(a, v) {
			return true
		}
	}
	for _, e := range p.Env {
		if strings.Contains(e, v) {
			return true
		}
	}
	return false
}

// BodyRe compiles the response rule with placeholders taken literally.
func (p *Project) BodyRe(vars map[string]string) (*regexp.Regexp, error) {
	if p.Health.Body == "" {
		return nil, nil
	}
	q := make(map[string]string, len(vars))
	for k, v := range vars {
		q[k] = regexp.QuoteMeta(v)
	}
	return regexp.Compile(Expand(p.Health.Body, q))
}

type projectFile struct {
	Project []Project `toml:"project"`
}

const projectHeader = "# 项目列表，由 LPanel 写入。可以手工修改，重启面板后生效。\n# 注释会在下次从网页保存时丢失，上一份内容保存在 projects.toml.bak。\n\n"

func LoadProjects(dir string) ([]Project, error) {
	var f projectFile
	path := filepath.Join(dir, "projects.toml")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err := decode(path, &f); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i := range f.Project {
		p := &f.Project[i]
		p.Normalize()
		// Older panels ignored every update option when smooth switching
		// was off. A dormant invalid option must not prevent startup or the
		// adoption of unrelated projects. Keep the original values and check
		// them before a deployment or an explicit settings edit.
		launch := *p
		if !p.Update.Enabled && p.Mode != Watch && p.Update.ValidateRelease() != nil {
			launch.Update = Update{}
			launch.Normalize()
		}
		if err := launch.Validate(); err != nil {
			return nil, fmt.Errorf("projects.toml 中的项目 %q：%w", or2(p.Name, p.ID), err)
		}
		if seen[p.ID] {
			return nil, fmt.Errorf("projects.toml 中有重复的项目 ID %q", p.ID)
		}
		seen[p.ID] = true
	}
	return f.Project, nil
}

func SaveProjects(dir string, list []Project) error {
	var b bytes.Buffer
	b.WriteString(projectHeader)
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(projectFile{list}); err != nil {
		return err
	}
	path := filepath.Join(dir, "projects.toml")
	if old, err := os.ReadFile(path); err == nil {
		if err := store.WriteFile(path+".bak", old, 0o600); err != nil {
			return err
		}
	}
	return store.WriteFile(path, b.Bytes(), 0o600) // env values may hold secrets
}

// NewID derives a stable id from the name; it never changes on rename.
func NewID(name string, taken func(string) bool) string {
	s := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(s) > 24 {
		s = strings.Trim(s[:24], "-")
	}
	if s != "" && !taken(s) {
		return s
	}
	if s == "" {
		s = "p"
	}
	for {
		b := make([]byte, 3)
		rand.Read(b)
		if id := s + "-" + hex.EncodeToString(b); !taken(id) {
			return id
		}
	}
}

// trimPath also removes the quotes Windows adds in "Copy as path".
func trimPath(s string) string {
	s = strings.Trim(strings.TrimSpace(s), `"`)
	if s == "" {
		return ""
	}
	return filepath.Clean(s)
}

func compact(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func or(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func or2(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
