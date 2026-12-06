// windowsize.go — 主窗口默认尺寸：按主显示器工作区的比例算，不写死像素。
//
// 为什么不用固定值：主屏可能是 1366×768 的笔记本，也可能是 2560×1440 的台式屏。
// 写死 900×640 在前者占满半屏尚可，在后者只有 35%，界面显得空旷；
// 写死 1600×1000 在笔记本上又会超出屏幕。按比例取并在上下限内夹紧，两端都合适。
//
// 比例取值：宽 62%、高 74%。高比例更大是因为窗口主体是纵向布局
// （标题栏 + 内容 + 底栏），高度不够时普通模式的圆环会被压。

package main

const (
	// 默认尺寸的上下限（像素）。下限保证普通模式排版不被压坏；
	// 上限避免在超宽屏上拉出一片空旷的空白。
	defWinMinW = 900
	defWinMaxW = 1600
	defWinMinH = 620
	defWinMaxH = 1040

	defWinRatioW = 0.62
	defWinRatioH = 0.74
)

// defaultWindowSize 返回主窗口默认宽高（按主屏工作区比例，夹在上下限内）。
// 拿不到显示器信息时退回下限，保证窗口一定可见可用。
func defaultWindowSize() (int, int) {
	ms := wlMonitors()
	primary, ok := wlPrimaryMonitor(ms)
	if !ok {
		if len(ms) == 0 {
			return defWinMinW, defWinMinH
		}
		primary = ms[0]
	}
	work := primary.Info.Work
	w := int(float64(work.width()) * defWinRatioW)
	h := int(float64(work.height()) * defWinRatioH)
	return clampInt(w, defWinMinW, defWinMaxW), clampInt(h, defWinMinH, defWinMaxH)
}

// minWindowSize 返回窗口最小尺寸：默认尺寸的 72%，且不低于排版底线。
// 允许用户缩小，但缩到排版散架之前就该停住。
func minWindowSize() (int, int) {
	w, h := defaultWindowSize()
	return clampInt(int(float64(w)*0.72), defWinMinW*72/100, w),
		clampInt(int(float64(h)*0.72), defWinMinH*72/100, h)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
