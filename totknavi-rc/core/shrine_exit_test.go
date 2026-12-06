// shrine_exit_test.go — 神庙锁定出庙判定的回归测试。
//
// 覆盖 2026-11-15 实测的 bug：从天空进入空岛神庙后，扫描锁到传送前的地底
// 残影坐标 (-1439.1, -2005.2, -674.3)，旧判定因 |x|>400 而误认为已出庙，
// 导致锁定失效、地图跳到地下层。

package main

import "testing"

func TestClassifyShrineExit(t *testing.T) {
	// 天空神庙大门入口（实测：进入神庙时锁定的坐标）
	skyEntrance := [3]float32{-3867.0, 2673.5, 703.3}

	cases := []struct {
		name string
		cur  [3]float32
		want shrineExitKind
	}{
		{
			// 本 bug 的现场坐标：传送前的地底位置，被扫描残影槽读出来
			name: "残影锁: 地底旧坐标",
			cur:  [3]float32{-1439.1, -2005.2, -674.3},
			want: shrineExitBogus,
		},
		{
			name: "残影锁: 同层但远离入口",
			cur:  [3]float32{1500.0, -2400.0, 900.0},
			want: shrineExitBogus,
		},
		{
			name: "正常出庙: 回到大门入口",
			cur:  [3]float32{-3867.0, 2673.5, 703.3},
			want: shrineExitOK,
		},
		{
			name: "正常出庙: 门口附近 10m",
			cur:  [3]float32{-3870.0, 2680.0, 705.0},
			want: shrineExitOK,
		},
		{
			name: "仍在庙内: 局部坐标系",
			cur:  [3]float32{20.5, 54.5, 12.0},
			want: shrineExitStay,
		},
		{
			name: "仍在庙内: 局部坐标系负值",
			cur:  [3]float32{-120.0, -80.0, -300.0},
			want: shrineExitStay,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := classifyShrineExit(c.cur, skyEntrance)
			if got != c.want {
				t.Errorf("classifyShrineExit(%v) = %v (%s), want %v",
					c.cur, got, why, c.want)
			}
		})
	}
}

// TestShrineExitBogusNotTreatedAsExit 明确钉住 bug 行为：
// 地底残影坐标绝不能判成「可信出庙」，否则锁定被解除、地图跳到地下。
func TestShrineExitBogusNotTreatedAsExit(t *testing.T) {
	skyEntrance := [3]float32{-3867.0, 2673.5, 703.3}
	// 日志实测坐标
	bogus := [3]float32{-1439.1, -2005.2, -674.3}

	got, why := classifyShrineExit(bogus, skyEntrance)
	if got == shrineExitOK {
		t.Fatalf("地底残影坐标被误判为出庙 (%s) —— 这正是本次要修的 bug", why)
	}
	if got != shrineExitBogus {
		t.Errorf("expected shrineExitBogus, got %v (%s)", got, why)
	}

	// 该坐标确实会被判层成地下 19，这是用户看到的现象；判层本身没错，
	// 错的是不该拿它当出庙依据。
	if l := layerOf(bogus[0], bogus[1], bogus[2]); l != 19 {
		t.Logf("note: 残影坐标判层为 %d（预期 19 地下）", l)
	}
}

// TestShrineExitPreservesSkyLayer 守住核心诉求：进天空神庙后，
// 只要锁定保持，对外坐标就停在入口，判层始终是天空 20。
func TestShrineExitPreservesSkyLayer(t *testing.T) {
	skyEntrance := [3]float32{-3867.0, 2673.5, 703.3}

	if l := layerOf(skyEntrance[0], skyEntrance[1], skyEntrance[2]); l != 20 {
		t.Fatalf("天空神庙入口判层应为 20，实际 %d", l)
	}

	// 模拟锁定期间连续读到残影坐标：每次都应判为 bogus，入口保持不变。
	bogus := [3]float32{-1439.1, -2005.2, -674.3}
	for i := 0; i < 5; i++ {
		if kind, _ := classifyShrineExit(bogus, skyEntrance); kind != shrineExitBogus {
			t.Fatalf("第 %d 拍应判为残影锁，实际 %v", i+1, kind)
		}
		if l := layerOf(skyEntrance[0], skyEntrance[1], skyEntrance[2]); l != 20 {
			t.Fatalf("锁定保持时入口判层应恒为 20，第 %d 拍为 %d", i+1, l)
		}
	}
}
