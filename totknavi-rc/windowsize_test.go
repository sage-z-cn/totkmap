package main

import "testing"

// TestDefaultWindowSize 默认窗口尺寸必须落在上下限内，且最小尺寸不超过默认尺寸。
// 这两条保证了：① 小屏笔记本上不会超出屏幕；② 用户缩小窗口时不会缩到排版散架。
func TestDefaultWindowSize(t *testing.T) {
	w, h := defaultWindowSize()
	t.Logf("default = %dx%d", w, h)
	if w < defWinMinW || w > defWinMaxW {
		t.Errorf("default width %d out of [%d, %d]", w, defWinMinW, defWinMaxW)
	}
	if h < defWinMinH || h > defWinMaxH {
		t.Errorf("default height %d out of [%d, %d]", h, defWinMinH, defWinMaxH)
	}

	mw, mh := minWindowSize()
	t.Logf("min = %dx%d", mw, mh)
	if mw > w {
		t.Errorf("min width %d > default width %d", mw, w)
	}
	if mh > h {
		t.Errorf("min height %d > default height %d", mh, h)
	}
}
