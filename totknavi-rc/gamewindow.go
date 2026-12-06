// gamewindow.go — 游戏窗口最大化。
//
// 背景：PC 重编译版没有「启动即最大化」的配置项，totk.ini 只有 window_size /
// fullscreen。用户在 TOTKnavi 里点「启动游戏」后，游戏窗口仍按 1920x1080 打开，
// 每次都要手动点最大化。
//
// 做法：LaunchGame 拉起游戏后调用这里，轮询等待主窗口可见，再用
// SetWindowPlacement(SW_SHOWMAXIMIZED) 把它设为「窗口化最大化」——保留标题栏
// 与任务栏，不进入全屏。只处理 PC 重编译版（totk.exe）；模拟器的窗口属于模拟器
// 自己的界面，不应改动。每局只执行一次：用户之后手动还原/拖动窗口不再干预。

package main

import (
	"strings"
	"time"
)

const (
	gameWindowPollInterval = 250 * time.Millisecond
	gameWindowWaitTimeout  = 3 * time.Minute
)

// isPCGameProcess 判断进程名是否为 PC 重编译版游戏本体（totk.exe，忽略大小写）。
func isPCGameProcess(name string) bool {
	return strings.EqualFold(name, "totk.exe")
}

// maximizeGameWindowWhenReady 等游戏主窗口出现后把它最大化一次。
// 游戏启动后要先读 romfs/着色器，窗口通常几秒后才可见，所以按固定间隔轮询；
// 进程提前退出或等待超时就放弃。
func (a *App) maximizeGameWindowWhenReady(pid uint32) {
	deadline := time.Now().Add(gameWindowWaitTimeout)
	for {
		if hwnd := wlFindMainWindow(pid, false); hwnd != 0 {
			if zoomed, _, _ := wlIsZoomed.Call(hwnd); zoomed != 0 {
				a.guiLog("游戏窗口已是最大化（PID %d）", pid)
				return
			}
			if !wlMaximize(hwnd) {
				a.guiLog("游戏窗口最大化失败（PID %d）", pid)
				return
			}
			// 跨线程 SetWindowPlacement 是异步投递的，稍等确认后再落日志。
			for i := 0; i < 15; i++ {
				if zoomed, _, _ := wlIsZoomed.Call(hwnd); zoomed != 0 {
					a.guiLog("游戏窗口已最大化（PID %d，窗口化，非全屏）", pid)
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			a.guiLog("游戏窗口最大化请求已发送（PID %d）", pid)
			return
		}
		if !gwProcessAlive(pid) {
			return
		}
		if time.Now().After(deadline) {
			a.guiLog("等待游戏窗口超时（PID %d），未执行最大化", pid)
			return
		}
		time.Sleep(gameWindowPollInterval)
	}
}
