// LPanel supervises programs and deploys releases by restart or an optional
// HTTP traffic switch. One executable holds the panel, the gate and the tools.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"lpanel/internal/api"
	"lpanel/internal/auth"
	"lpanel/internal/config"
	"lpanel/internal/gate"
	"lpanel/internal/logs"
	"lpanel/internal/manager"
	"lpanel/internal/process"
	"lpanel/internal/service"
	"lpanel/internal/store"
	"lpanel/web"
)

var version = "dev"

const usage = `LPanel %s

用法：
  LPanel                      启动管理面板
  LPanel passwd               设置或重置管理员密码（会让所有已登录的浏览器退出）
  LPanel service install      注册为系统服务，开机自动启动（需要管理员/root）
  LPanel service uninstall    删除服务。项目程序继续运行；流量入口在运行时需要加 --force，
                              因为它会被停止，平滑更新项目的对外端口会中断
  LPanel service start|stop|restart|status
                              升级面板或修改 config.toml 后用 restart，项目不受影响
  LPanel version

所有命令都可以加 --dir <目录>，默认是程序所在目录。
`

func main() {
	if len(os.Args) > 2 && os.Args[1] == process.InterruptCommand {
		os.Exit(process.RunInterrupt(os.Args[2]))
	}
	cmd, rest := "", os.Args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		cmd, rest = rest[0], rest[1:]
	}
	sub := ""
	if cmd == "service" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		sub, rest = rest[0], rest[1:]
	}
	fl := flag.NewFlagSet("LPanel", flag.ContinueOnError)
	fl.Usage = func() { fmt.Fprintf(os.Stderr, usage, version) }
	dirFlag := fl.String("dir", "", "")
	force := fl.Bool("force", false, "")
	if fl.Parse(rest) != nil {
		os.Exit(2)
	}
	dir, err := home(*dirFlag)
	if err == nil {
		switch cmd {
		case "":
			err = runPanel(dir)
		case "gate":
			err = runGate(dir)
		case "passwd":
			err = passwd(dir)
		case "service":
			err = serviceCmd(dir, sub, *force)
		case "version":
			fmt.Println("LPanel", version, runtime.GOOS+"/"+runtime.GOARCH)
		default:
			fl.Usage()
			os.Exit(2)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
}

func home(flagDir string) (string, error) {
	if flagDir != "" {
		return filepath.Abs(flagDir)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if e, err := filepath.EvalSymlinks(exe); err == nil {
		exe = e
	}
	return filepath.Dir(exe), nil
}

func prepare(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		return err
	}
	return store.PrivateDir(filepath.Join(dir, "data"))
}

// logger writes to a rotating file, and to the console when there is one.
func logger(dir, name string, max int64, keep int) *log.Logger {
	var w io.Writer = &logs.Writer{Path: filepath.Join(dir, "logs", name), Max: max, Keep: keep}
	if service.Interactive() {
		w = io.MultiWriter(w, os.Stderr)
	}
	return log.New(w, "", log.LstdFlags)
}

func runPanel(dir string) error {
	if err := prepare(dir); err != nil {
		return err
	}
	lock, ok := store.Lock(filepath.Join(dir, "data", "panel.lock"))
	if !ok {
		return errors.New("这个目录的面板已在运行")
	}
	defer lock.Close()
	cfg, err := config.Load(dir)
	if err != nil {
		return err
	}
	lg := logger(dir, "panel.log", 10<<20, 3)
	handled, err := service.Run(service.PanelName, func(ctx context.Context) error { return servePanel(ctx, dir, cfg, lg, true) })
	if handled {
		if err != nil {
			lg.Printf("面板退出：%v", err)
		}
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return servePanel(ctx, dir, cfg, lg, !service.Interactive())
}

func servePanel(ctx context.Context, dir string, cfg *config.Panel, lg *log.Logger, asService bool) error {
	a, err := auth.New(filepath.Join(dir, "data"), time.Duration(cfg.Web.SessionHours)*time.Hour)
	if err != nil {
		return err
	}
	var gs manager.GateService
	if asService && service.Installed(service.GateName) {
		gs = service.Gate{}
	}
	// The manager installs the gate just before starting it. Leave a running
	// gate's executable alone when only the panel is restarted.
	m, err := manager.New(dir, version, cfg, gs, lg)
	if err != nil {
		return err
	}
	defer m.Close()
	files := web.Files()
	if _, err := fs.Stat(files, "index.html"); err != nil {
		lg.Printf("这个版本没有包含网页界面，请用 scripts/build 构建")
	}
	srv := &http.Server{
		Handler:           (&api.Server{M: m, Auth: a, Config: cfg, Files: files, Service: asService}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	l, err := net.Listen("tcp", cfg.Web.Listen)
	if err != nil {
		return fmt.Errorf("面板无法监听 %s：%w", cfg.Web.Listen, err)
	}
	scheme := "http"
	if cfg.Web.TLSCert != "" {
		cert, err := tls.LoadX509KeyPair(cfg.Web.TLSCert, cfg.Web.TLSKey)
		if err != nil {
			return fmt.Errorf("无法读取证书：%w", err)
		}
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		l, scheme = tls.NewListener(l, srv.TLSConfig), "https"
	}
	lg.Printf("LPanel %s 已启动：%s://%s （目录 %s）", version, scheme, show(cfg.Web.Listen), dir)
	if ap, err := netip.ParseAddrPort(cfg.Web.Listen); err != nil || !ap.Addr().IsLoopback() {
		lg.Printf("注意：面板对外开放，其他电脑能打开登录页。远程变更：%v。修改 config.toml 后重启面板生效", onOff(cfg.Web.AllowRemoteChanges))
	}
	if a.NeedsSetup() {
		lg.Printf("还没有设置密码：请在服务器本机打开上面的地址设置，或运行 LPanel passwd")
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	lg.Printf("面板已退出，项目继续运行")
	return nil
}

func onOff(b bool) string {
	if b {
		return "已开启"
	}
	return "未开启（只能在服务器本机修改项目和上传版本）"
}

func show(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return listen
}

func gatePath(dir string) string {
	name := "LPanel-gate"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, "bin", name)
}

func runGate(dir string) error {
	if err := prepare(dir); err != nil {
		return err
	}
	data := filepath.Join(dir, "data")
	lock, ok := store.Lock(filepath.Join(data, "gate.lock"))
	if !ok {
		return errors.New("流量入口已在运行")
	}
	defer lock.Close()
	lg := logger(dir, "gate.log", 10<<20, 3)
	run := func(ctx context.Context) error {
		g, err := gate.New(data, lg)
		if err != nil {
			lg.Printf("流量入口无法启动：%v", err)
			return err
		}
		lg.Printf("流量入口 v%d 已启动", gate.Version)
		err = g.Serve(ctx, data)
		lg.Printf("流量入口已退出 %v", errText(err))
		return err
	}
	if handled, err := service.Run(service.GateName, run); handled {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func readSecret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	if term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func passwd(dir string) error {
	if err := prepare(dir); err != nil {
		return err
	}
	p, err := readSecret("新密码（至少 6 个字符）：")
	if err != nil {
		return err
	}
	if err := auth.CheckPassword(p); err != nil {
		return err
	}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		again, err := readSecret("再输入一次：")
		if err != nil {
			return err
		}
		if again != p {
			return errors.New("两次输入不一致")
		}
	}
	if err := auth.SetPassword(filepath.Join(dir, "data"), p); err != nil {
		return err
	}
	store.NewAudit(filepath.Join(dir, "data")).Add(store.Actor{User: "命令行", IP: "本机"}, "", "重置密码", nil, "")
	fmt.Println("密码已设置。之前登录的浏览器需要重新登录。")
	return nil
}

func serviceCmd(dir, sub string, force bool) error {
	switch sub {
	case "install":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if err := prepare(dir); err != nil {
			return err
		}
		if _, err := config.Load(dir); err != nil {
			return err
		}
		if err := manager.InstallGate(gatePath(dir)); err != nil {
			return err
		}
		if err := service.Install(dir, exe, gatePath(dir)); err != nil {
			return err
		}
		fmt.Println("已注册服务。现在启动：LPanel service start")
		return nil
	case "uninstall":
		gate, err := service.Uninstall(force)
		if err != nil {
			return err
		}
		if gate {
			fmt.Println("已删除服务，流量入口已停止，平滑更新项目的对外端口暂时不通。项目程序仍在运行，再次启动面板后会自动接管并恢复入口。")
		} else {
			fmt.Println("已删除服务。正在运行的项目没有受影响，再次启动面板后会自动接管。")
		}
		return nil
	case "start":
		return service.Start(service.PanelName)
	case "stop":
		return service.Stop(service.PanelName)
	case "restart":
		if err := service.Stop(service.PanelName); err != nil {
			return err
		}
		if err := service.Start(service.PanelName); err != nil {
			return err
		}
		fmt.Println("面板服务已重启，正在运行的项目不受影响。")
		return nil
	case "status", "":
		fmt.Print(service.Status())
		return nil
	}
	return fmt.Errorf("未知的操作：%s", sub)
}
