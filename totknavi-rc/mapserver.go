package main

// GUI 内置网页地图静态托管。
//
// 内嵌地图此前只有核心（totknavi-core.exe）在 8766 上托管 app/ 时才可用：
// 定位服务没启动 → 8766 无监听 → 地图页只能显示“定位服务未启动”。
// 这里由 GUI 自己在 127.0.0.1 上常驻托管同一份 app/，核心开不开都能看图；
// 网页里的 /pos 轮询仍按原逻辑连 8766，核心起来后自动接上，无需重载 iframe。

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// localMapPort 固定端口：地图的 localStorage / Service Worker 按 origin 隔离，
// 每次换端口会丢跟随、层级等地图设置。被占用时顺延 8768、8769…
const localMapPort = 8767

// localMapRoot 定位网页地图目录：
// 自定义 map_dir.txt → exe 同级 app/（发布布局）→ exe 上级 app/ → 工作目录 app/ 与 ../app。
func (a *App) localMapRoot() string {
	roots := []string{}
	if custom := a.GetMapDir(); custom != "" {
		roots = append(roots, custom)
	}
	roots = append(roots, filepath.Join(a.workDir, "app"))
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		roots = append(roots,
			filepath.Join(exeDir, "app"),
			filepath.Join(exeDir, "..", "app"),
		)
	}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots,
			filepath.Join(wd, "app"),
			filepath.Join(wd, "..", "app"),
		)
	}
	for _, r := range roots {
		if st, err := os.Stat(filepath.Join(r, "index.html")); err == nil && !st.IsDir() {
			return r
		}
	}
	return ""
}

// startLocalMapServer 启动 GUI 自带地图托管；没有 app/ 时静默跳过（地图回退在线站点）。
func (a *App) startLocalMapServer() {
	root := a.localMapRoot()
	if root == "" {
		return
	}
	var ln net.Listener
	var err error
	for port := localMapPort; port < localMapPort+10; port++ {
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			break
		}
	}
	if ln == nil {
		logToFile(a, fmt.Sprintf("内置地图托管失败：%v", err))
		return
	}
	srv := &http.Server{Handler: a.mapHandler(root)}
	url := fmt.Sprintf("http://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)

	a.mu.Lock()
	a.localRoot = root
	a.localMapURL = url
	a.mapSrv = srv
	a.mu.Unlock()

	go srv.Serve(ln)
	logToFile(a, fmt.Sprintf("内置地图已托管：%s -> %s", url, root))
}

// mapHandler 托管 app/ 静态文件，并给页面提供核心地址。
//
// ★ 为什么需要：网页地图的 /pos、/progress、/target 等接口都连定位核心，
// 而 core 端口是动态的（8766 起，被占用就顺延）。页面里原本写死 8766，
// 一旦 8766 被别的程序占走（例如同时开着的旧版 navi），core 落到 8768，
// 页面仍然去问 8766 → 拿不到坐标 → 红点永远停在初始位置、不跟随。
//
// 两条通路：
//   - index.html 加载时注入 window.XNAVI_CORE_API（核心已在跑时立即可用）；
//   - GET /__coreapi 返回当前核心地址（页面轮询，覆盖"核心比页面晚起来"的情况）。
func (a *App) mapHandler(root string) http.Handler {
	files := http.FileServer(http.Dir(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/__coreapi" {
			a.serveCoreAPI(w)
			return
		}
		if p == "/" || p == "/index.html" {
			a.serveIndexWithCoreAPI(w, root)
			return
		}
		files.ServeHTTP(w, r)
	})
}

// serveCoreAPI 返回当前核心地址（JSON），页面据此切换 /pos 等请求的目标端口。
func (a *App) serveCoreAPI(w http.ResponseWriter) {
	api := ""
	if port := a.corePortOrZero(); port != 0 {
		api = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = fmt.Fprintf(w, `{"api":%q}`, api)
}

// serveIndexWithCoreAPI 输出 index.html，并在 </head> 前插入核心地址。
func (a *App) serveIndexWithCoreAPI(w http.ResponseWriter, root string) {
	b, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	api := ""
	if port := a.corePortOrZero(); port != 0 {
		api = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	// 端口未知时注入空串：页面据此回退到自身探测，而不是硬连一个可能错的端口。
	script := fmt.Sprintf("<script>window.XNAVI_CORE_API=%q;</script>", api)
	html := strings.Replace(string(b), "</head>", script+"\n</head>", 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(html))
}

// corePortOrZero 当前核心监听端口（未启动返回 0）。
func (a *App) corePortOrZero() int {
	a.mu.Lock()
	on := a.cmd != nil && a.cmd.Process != nil
	a.mu.Unlock()
	if !on {
		return 0
	}
	return probeCorePort()
}

// stopLocalMapServer 随 GUI 退出关闭内置地图托管。
func (a *App) stopLocalMapServer() {
	a.mu.Lock()
	srv := a.mapSrv
	a.mapSrv = nil
	a.localMapURL = ""
	a.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}
}

// LocalMapURL 内置地图托管的 origin（无 app/ 目录时为空串），前端挂 iframe 用。
func (a *App) LocalMapURL() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.localMapURL
}
