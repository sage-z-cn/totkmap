package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// appVersion 只在发布那一刻改（项目铁律：没 push 前不另起版本号）。
const appVersion = "v4.0.0-rc3"

// App Wails 外壳：只做三件事——拉起/停止 core、把 core 日志转给界面、报版本。
// 定位与存档的开关全部走 core 的 /control，外壳不掺和业务。
// Config GUI 持久化配置（xnavi-gui-config.json）。
//
// 与 core 的 --emu 参数、游戏进程 watcher、窗口联动共享同一份文件。
type Config struct {
	// Emu 目标平台："auto"（默认）/ "ryujinx" / "eden" / "pc"。
	Emu string `json:"emu,omitempty"`
	// AutoStartOnGame 检测到游戏启动时自动拉起核心（默认 true）。
	AutoStartOnGame *bool `json:"autoStartOnGame,omitempty"`
	// GameExe PC 重编译版游戏本体路径；为空时按常见目录自动探测。
	GameExe string `json:"gameExe,omitempty"`
	// AutoMoveToSecondary 定位成功后把窗口移到游戏所在屏之外的屏幕并最大化（默认 true）。
	AutoMoveToSecondary *bool `json:"autoMoveToSecondary,omitempty"`
	// AutoMoveTarget 目标显示器设备名（如 `\\.\DISPLAY2`）；空或 auto 时自动选择。
	AutoMoveTarget string `json:"autoMoveTarget,omitempty"`

	// 以下字段 v4 界面不再使用，但旧版（v3.x）配置文件里有；保留是为了
	// 读入后原样写回，不把用户已有的设置清掉。
	SaveDirRyujinx  string `json:"saveDirRyujinx,omitempty"`
	SaveDirEden     string `json:"saveDirEden,omitempty"`
	TLS             bool   `json:"tls,omitempty"`
	AutoOpenMap     *bool  `json:"autoOpenMap,omitempty"`
	AutoSwitchToMap *bool  `json:"autoSwitchToMap,omitempty"`
}

type App struct {
	mu      sync.Mutex
	ctx     context.Context
	workDir string
	cmd     *exec.Cmd
	logPath string
	logOff  int64
	overlay *overlayManager
	cfg     *Config

	// GUI 自带网页地图托管（mapserver.go）：核心未启动时也能看地图
	// 注意：目录路径用 localMapRoot 字段，不能叫 mapRoot —— 与 updater.go 的 mapRoot() 方法重名。
	mapSrv      *http.Server
	localRoot   string
	localMapURL string

	// 游戏进程 watcher 状态（全部由 mu 保护，见 gamewatch.go）
	gamePid     uint32 // 当前识别到的游戏进程 PID（0 = 未运行）
	gameName    string // 游戏进程名（原样，未转小写）
	gameRunning bool   // 游戏是否在运行（去抖后）
	userStopped bool   // 用户手动停止过核心 → 本局不再自动启动
	coreGamePid uint32 // 核心当前服务的游戏 PID（用于识别游戏重启）

	// 定位后自动移屏的还原快照（window_layout.go）
	windowSaved    bool
	savedPlacement wlWindowPlacement
	// moveTargetName 移屏目标显示器的设备名。不存 HMONITOR：显示器模式切换/换线后句柄会失效。
	moveTargetName string
}

func NewApp() *App {
	dir := "."
	if wd := argValue("--workdir="); wd != "" {
		dir = wd // 助手进程（.update/upd.exe）从父目录运行，必须显式指定
	} else if exe, err := os.Executable(); err == nil {
		dir = filepath.Dir(exe)
		if filepath.Base(dir) == ".update" { // 没传参数也不能把 .update 当工作目录
			dir = filepath.Dir(dir)
		}
	}
	return &App{
		workDir: dir,
		logPath: filepath.Join(dir, "totknavi-core-out.log"),
		overlay: newOverlayManager(dir),
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.mu.Lock()
	a.cfg = a.loadConfig()
	a.mu.Unlock()
	applyPendingExe(a) // 上次更新把 totknavi.exe 换掉了，这里清残留
	a.rotateCoreLog()  // GUI 启动即归档上次日志
	a.startLocalMapServer() // GUI 自带地图托管：核心未启动也能看地图
	go a.watchGame(ctx)     // 游戏进程 watcher：自动启动/停止核心 + 移屏还原
	go a.ensureWindowVisible()
	go a.SyncCloudProfiles() // 静默同步云端 PC L1 配置单（失败不打扰）
}

func (a *App) onShutdown(ctx context.Context) {
	if a.overlay != nil {
		a.overlay.Shutdown()
	}
	a.stopLocalMapServer()
	a.StopCore()
}

// Version 供界面显示（也写进 /pos 之外的地方）。
func (a *App) Version() string { return appVersion }

func (a *App) corePath() string { return filepath.Join(a.workDir, "totknavi-core.exe") }

// rotateCoreLog 每次启动 core 前把上次日志归档为带时间戳的 .log，最多保留 7 份。
func (a *App) rotateCoreLog() {
	const keep = 7
	if st, e := os.Stat(a.logPath); e != nil || st.Size() == 0 {
		return
	}
	stamp := time.Now().Format("20060102-150405")
	archived := filepath.Join(a.workDir, "totknavi-core-out-"+stamp+".log")
	if err := os.Rename(a.logPath, archived); err != nil {
		return
	}
	matches, _ := filepath.Glob(filepath.Join(a.workDir, "totknavi-core-out-*.log"))
	if len(matches) > keep {
		sort.Strings(matches)
		for _, old := range matches[:len(matches)-keep] {
			_ = os.Remove(old)
		}
	}
}

// StartCore 拉起核心。**不带 --autostart**：定位由界面经 /control 开启（Q3）。
func (a *App) StartCore() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cmd != nil && a.cmd.Process != nil {
		return "already running"
	}
	// 用户主动点开始 → 清除「本局已手动停止」，之后游戏重启仍会自动拉起。
	a.userStopped = false
	if err := a.startCoreLocked(); err != nil {
		return err.Error()
	}
	return "started"
}

// startCoreInternal 按当前配置拉起核心（供游戏 watcher 自动启动用，错误直接返回）。
func (a *App) startCoreInternal() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cmd != nil && a.cmd.Process != nil {
		return nil
	}
	return a.startCoreLocked()
}

// startCoreLocked 实际启动核心子进程（调用方必须已持有 a.mu）。
// 先结束系统里本 GUI 不认识的孤儿核心，避免它继续占着 8766 端口。
func (a *App) startCoreLocked() error {
	exe := a.corePath()
	if _, err := os.Stat(exe); err != nil {
		return fmt.Errorf("找不到核心程序 totknavi-core.exe（应与本程序同目录）")
	}
	killOrphanCore()
	// 日志按会话轮转：每次启动 core 前归档上次日志，最多保留 7 份，本次日志干净。
	a.rotateCoreLog()
	f, err := os.OpenFile(a.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("无法写日志: %v", err)
	}
	args := []string{"--no-open"}
	if a.cfg != nil {
		// 核心的钥匙 id 是 totkpc；界面/配置里允许写成 pc，这里统一映射。
		if emu := strings.TrimSpace(a.cfg.Emu); emu != "" && emu != "auto" {
			if emu == "pc" {
				emu = "totkpc"
			}
			args = append(args, "--emu="+emu)
		}
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = a.workDir
	// 隐藏控制台窗口，避免弹黑框；输出走上面的日志文件。
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		f.Close()
		return fmt.Errorf("启动失败: %v", err)
	}
	a.cmd = cmd
	go func() {
		cmd.Wait()
		f.Close()
		a.mu.Lock()
		if a.cmd == cmd {
			a.cmd = nil
		}
		a.mu.Unlock()
	}()
	return nil
}

// StopCore 仅用于退出程序时收尾；日常"停止导航"必须走 /control，不能杀进程。
func (a *App) StopCore() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopCoreLocked()
	return "stopped"
}

// startLocateOnCore 通知核心开始定位（游戏 watcher 自动拉起核心后调用）。
//
// 核心不带 --autostart 启动时只跑 HTTP 与存档解析，定位模块是关的；
// 只拉起进程不开启定位，界面会一直停在「还没开始」，用户还得再点一次。
// 这里直接走 /control，和界面点「开始导航」是同一条路径。
func (a *App) startLocateOnCore() {
	// 核心刚 Start，端口可能还没 listen；重试到就绪为止。
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if port := probeCorePort(); port != 0 {
			body := strings.NewReader(`{"target":"locate","action":"start"}`)
			req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/control", port), body)
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			client := &http.Client{Timeout: 3 * time.Second}
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					a.guiLog("已通知核心开始定位")
					return
				}
			}
			a.guiLog("通知核心开始定位失败：%v", err)
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	a.guiLog("通知核心开始定位超时：核心端口未就绪")
}

// stopCoreLocked 结束核心子进程（调用方必须已持有 a.mu）。
func (a *App) stopCoreLocked() {
	if a.cmd != nil && a.cmd.Process != nil {
		_ = a.cmd.Process.Kill()
		a.cmd = nil
	}
}

// configPath GUI 配置文件路径。
func (a *App) configPath() string { return filepath.Join(a.workDir, "xnavi-gui-config.json") }

// loadConfig 读配置文件并补齐默认值（缺失的布尔项按 true 处理）。
func (a *App) loadConfig() *Config {
	cfg := &Config{}
	if buf, err := os.ReadFile(a.configPath()); err == nil {
		_ = json.Unmarshal(buf, cfg)
	}
	if cfg.AutoStartOnGame == nil {
		t := true
		cfg.AutoStartOnGame = &t
	}
	if cfg.AutoMoveToSecondary == nil {
		t := true
		cfg.AutoMoveToSecondary = &t
	}
	return cfg
}

// SaveConfig 保存并替换内存中的配置。
// 必须持有 a.mu：移屏/进程 watcher 都在锁内读 a.cfg，指针裸替换属于数据竞争。
func (a *App) SaveConfig(c Config) string {
	cfg := c
	a.mu.Lock()
	a.cfg = &cfg
	a.mu.Unlock()
	if buf, err := json.MarshalIndent(cfg, "", "  "); err == nil {
		_ = os.WriteFile(a.configPath(), buf, 0644)
	}
	return "已保存"
}

// LoadConfig 读当前配置（首次调用时从磁盘加载）。
func (a *App) LoadConfig() Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg == nil {
		a.cfg = a.loadConfig()
	}
	return *a.cfg
}

func (a *App) CoreRunning() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cmd != nil && a.cmd.Process != nil
}

// PollLogs 增量读取核心日志（界面日志面板用）。
func (a *App) PollLogs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	fi, err := os.Stat(a.logPath)
	if err != nil {
		return nil
	}
	if fi.Size() < a.logOff {
		a.logOff = 0 // 文件被重建
	}
	if fi.Size() == a.logOff {
		return nil
	}
	f, err := os.Open(a.logPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	if _, err := f.Seek(a.logOff, 0); err != nil {
		return nil
	}
	buf := make([]byte, fi.Size()-a.logOff)
	n, _ := f.Read(buf)
	a.logOff += int64(n)
	if n == 0 {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < n; i++ {
		if buf[i] == '\n' {
			line := string(buf[start:i])
			if line != "" {
				out = append(out, line)
			}
			start = i + 1
		}
	}
	a.logOff -= int64(n - start) // 不完整的尾行留到下次
	return out
}

// argValue 取 --key=value 形式的参数值。
func argValue(prefix string) string {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix)
		}
	}
	return ""
}

// RestartApp 用当前 exe 重新拉起自己并退出（更新程序本体后生效用）。
// 先停 core：core 的 exe 可能刚被换过，让新进程重新拉起新的 core。
func (a *App) RestartApp() string {
	a.StopCore()
	if hasPending(a) {
		bumpAttempts(a)
	}
	// 统一交给助手（等旧进程完全退出释放单实例锁 → 如有 pending 则替换 → 再启动 xnavi.exe），
	// 避免无 pending 时直接拉起新进程撞到旧进程的 SingleInstanceLock 后双双退出。
	if err := spawnHelper(a, true); err != nil {
		return "重启失败：" + err.Error()
	}
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	}
	time.Sleep(500 * time.Millisecond)
	os.Exit(0)
	return "restarting"
}

// WorkDir 程序所在目录（连接页显示离线地图路径用）。
func (a *App) WorkDir() string { return a.workDir }

// SetZoom 按缩放档位等比调整窗口尺寸。
// 基准取 defaultWindowSize()（与启动时的默认窗口一致），避免缩放档位把窗口
// 拽回写死的旧尺寸；内容由前端 CSS zoom 等比放大，这里同步放大窗口避免挤。
//
// ★ 最小尺寸必须用 minWindowSize()*v，不能用默认尺寸*v：
//   默认尺寸是按主屏比例算的（2560 屏上约 1587×1030），拿它当 min 会把窗口
//   锁死在默认大小、再也缩不回去。minWindowSize() 是默认的 72%，缩放档位下同样保留这层余量。
func (a *App) SetZoom(v float64) {
	if v <= 0 || v > 3 || a.ctx == nil {
		return
	}
	baseW, baseH := defaultWindowSize()
	minW, minH := minWindowSize()
	w, h := int(float64(baseW)*v), int(float64(baseH)*v)
	mw, mh := int(float64(minW)*v), int(float64(minH)*v)
	runtime.WindowSetMinSize(a.ctx, mw, mh)
	runtime.WindowSetSize(a.ctx, w, h)
}

// ToggleMaximise 切换最大化 / 还原，返回切换后的最大化状态。
// 无边框窗口下前端拿不到可靠的窗口状态，统一由后端读取再回传，避免图标与实际状态不同步。
func (a *App) ToggleMaximise() bool {
	if a.ctx == nil {
		return false
	}
	if runtime.WindowIsMaximised(a.ctx) {
		runtime.WindowUnmaximise(a.ctx)
	} else {
		runtime.WindowMaximise(a.ctx)
	}
	return runtime.WindowIsMaximised(a.ctx)
}

// IsMaximised 供前端在窗口状态可能被外部改变时（移屏 / 还原 / 用户双击标题栏）重新对齐图标。
func (a *App) IsMaximised() bool {
	if a.ctx == nil {
		return false
	}
	return runtime.WindowIsMaximised(a.ctx)
}

// OpenMap 用系统默认浏览器打开地图（与小地图浮窗共用「优先本地 / 在线」配置）。
// 本地存在离线地图且配置为优先本地时，自动按需拉起 core 并打开 http://127.0.0.1:<port>/botw/?follow=1；
// 否则自动回退到在线地图 https://totk.yalin.site/?follow=1。
func (a *App) OpenMap() string {
	src := "local"
	if a.overlay != nil {
		src = a.overlay.Status().Config.Source
	}
	url, _ := a.resolveMapURL(src, false, true, "rect")
	runtime.BrowserOpenURL(a.ctx, url)
	return url
}

// OpenUrl 用系统默认浏览器打开任意链接（网盘 / GitHub / 官网），仅允许 http/https 协议。
func (a *App) OpenUrl(url string) string {
	u := strings.TrimSpace(url)
	low := strings.ToLower(u)
	if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") {
		return ""
	}
	runtime.BrowserOpenURL(a.ctx, u)
	return u
}

// OpenLogDir 打开程序目录（日志与状态都在这里）。
func (a *App) OpenLogDir() string {
	_ = exec.Command("explorer", a.workDir).Start()
	return a.workDir
}

// CleanupStaleCore 结束上次残留的 core 进程。
// 新版设计：GUI 启动只显示界面，core 只在用户点定位时才拉起。所以启动时若发现
// 上一次会话遗留的 core，直接结束它，保证下一次定位跑的是全新进程（避免旧代码/旧状态）。
// 本 GUI 自己启动的 core（a.cmd）不在这里处理。
func (a *App) CleanupStaleCore() string {
	buf, err := os.ReadFile(filepath.Join(a.workDir, "status.json"))
	if err != nil {
		return ""
	}
	var st map[string]any
	if json.Unmarshal(buf, &st) != nil {
		return ""
	}
	// GUI 启动即清空上次会话的存档字段，避免显示上一次的 Ryujinx 目录/时间/来源标签。
	// 新 core 定位后会重新写入，界面自然更新。
	for _, k := range []string{"save", "saveSource", "saveMtime", "playtime", "koroks"} {
		delete(st, k)
	}
	if p, ok := st["progress"].(map[string]any); ok {
		for _, k := range []string{"save", "saveSource", "saveMtime", "playtime", "koroks"} {
			delete(p, k)
		}
	}
	if clean, e := json.Marshal(st); e == nil {
		_ = os.WriteFile(filepath.Join(a.workDir, "status.json"), clean, 0644)
	}
	pidF, _ := st["corePid"].(float64)
	pid := int(pidF)
	if pid <= 0 {
		return ""
	}
	a.mu.Lock()
	self := a.cmd != nil && a.cmd.Process != nil && a.cmd.Process.Pid == pid
	a.mu.Unlock()
	if self {
		return "" // 本进程启动的，不动
	}
	if !isStaleCoreProcess(pid, a.workDir) {
		return "" // PID 已被其他程序复用或已退出，绝不误杀
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return ""
	}
	_ = p.Kill()
	return fmt.Sprintf("已结束残留 core %d", pid)
}

// SaveInfo 从 status.json 读当前存档信息（对齐 v3.3.4：一次拿全 save/playtime/saveMtime/saveSource）。
// 直接读状态文件而不是走 /pos，避免 core 版本差异导致字段缺失。
func (a *App) SaveInfo() map[string]any {
	out := map[string]any{"save": "", "saveSource": "", "saveMtime": 0, "playtime": 0, "key": "", "emuVer": ""}
	buf, err := os.ReadFile(filepath.Join(a.workDir, "status.json"))
	if err != nil {
		return out
	}
	var st map[string]any
	if json.Unmarshal(buf, &st) != nil {
		return out
	}
	if v, ok := st["key"].(string); ok {
		out["key"] = v
	}
	if v, ok := st["emuVer"].(string); ok {
		out["emuVer"] = v
	}
	if v, ok := st["save"].(string); ok {
		out["save"] = v
	}
	if v, ok := st["saveSource"].(string); ok {
		out["saveSource"] = v
	}
	if v, ok := st["saveMtime"].(float64); ok {
		out["saveMtime"] = int64(v)
	}
	if p, ok := st["progress"].(map[string]any); ok {
		for _, k := range []string{"save", "saveSource", "saveMtime", "playtime", "koroks"} {
			if v, exists := p[k]; exists {
				out[k] = v
			}
		}
		// 18 项探索度：进度 tab 也走 status.json，避免 /progress 接口偶发 503。
		// 但必须以"当前存档存在"为门禁：core 停了以后 status.json 是残留快照，
		// 里面 counts/stats 是上一个存档的数据，save 已清空——此时不能带出，
		// 否则进度 tab 显示旧档数字、存档 tab 却显示无档，两边不同步。
		if sv, ok := p["save"].(string); ok && sv != "" {
			if v, exists := p["counts"]; exists {
				out["counts"] = v
			}
			if v, exists := p["stats"]; exists {
				out["stats"] = v
			}
		}
	}
	return out
}

// PickDir 让用户选一个目录（模拟器存档目录用）。
func (a *App) PickDir(title string) string {
	if title == "" {
		title = "选择目录"
	}
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: title})
	if err != nil {
		return ""
	}
	return dir
}


// pathExists 判断路径存在且不是目录（给启动游戏/地图目录探测复用）。
func pathExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
