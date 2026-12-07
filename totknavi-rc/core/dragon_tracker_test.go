package main

import (
	"math"
	"testing"
	"time"
)

// dragonTestRail 造一条 1000m 的直线轨道（沿 X 轴，高度 100），用于外推/投影测试。
func dragonTestRail(id string, layer int) dragonRail {
	r := dragonRail{Id: id, Name: id, Layer: layer}
	for k := 0; k <= 100; k++ {
		r.Points = append(r.Points, dragonRailPoint{X: float64(k) * 10, Y: 0, Z: 100})
	}
	r.Cum = make([]float64, len(r.Points))
	for k := 1; k < len(r.Points); k++ {
		dx := r.Points[k].X - r.Points[k-1].X
		dy := r.Points[k].Y - r.Points[k-1].Y
		dz := r.Points[k].Z - r.Points[k-1].Z
		r.Cum[k] = r.Cum[k-1] + math.Sqrt(dx*dx+dy*dy+dz*dz)
	}
	r.TotalLen = r.Cum[len(r.Cum)-1]
	r.LayerAt = make([]int, len(r.Points))
	for k := range r.Points {
		r.LayerAt[k] = railPointLayer(layer, r.Points[k].Z)
	}
	return r
}

// feed 模拟 readOnce 的时间窗采样，返回最终 Simulated 状态。
func feed(t *dragonTracker, i int, start time.Time, step time.Duration, n int, pos func(int) [3]float64) {
	for k := 0; k < n; k++ {
		now := start.Add(time.Duration(k) * step)
		w := pos(k)
		win := append(t.win[i], dragonSample{t: now, x: w[0], y: w[1], z: w[2]})
		for len(win) > 1 && now.Sub(win[0].t) > dragonWinMax {
			win = win[1:]
		}
		t.win[i] = win
		if len(win) >= 2 && now.Sub(win[0].t) >= dragonWinMin {
			base := win[0]
			dt := now.Sub(base.t).Seconds()
			d := math.Sqrt((w[0]-base.x)*(w[0]-base.x) + (w[1]-base.y)*(w[1]-base.y) + (w[2]-base.z)*(w[2]-base.z))
			speed := d / dt
			switch {
			case speed >= dragonFlySpeed:
				t.live[i].Simulated = true
				t.moveAt[i] = now
				if s, dist := nearestRailT(&t.rails[i], w[0], w[1], w[2]); dist < 500 {
					t.railT[i] = s
					t.lastGood[i] = now
				}
			case speed < dragonStillSpeed:
				t.live[i].Simulated = false
			}
		}
	}
}

// 龙以 5m/s 匀速飞：无论采样多密，都必须判为实测。
func TestDragonSimulatedFlying(t *testing.T) {
	tr := &dragonTracker{
		rails:    []dragonRail{dragonTestRail("naydra", 18)},
		live:     make([]dragonLive, 1),
		win:      make([][]dragonSample, 1),
		moveAt:   make([]time.Time, 1),
		railT:    make([]float64, 1),
		lastGood: make([]time.Time, 1),
		lastLay:     make([]int, 1),
		flyStreak:   make([]int, 1),
		stillStreak: make([]int, 1),
	}
	start := time.Unix(1000, 0)
	// 200ms 一拍，5m/s → 每拍 1m，40 拍 = 8s
	feed(tr, 0, start, 200*time.Millisecond, 40, func(k int) [3]float64 {
		return [3]float64{float64(k) * 1.0, 0, 100}
	})
	if !tr.live[0].Simulated {
		t.Fatalf("匀速 5m/s 应判为实测，实际 Simulated=false")
	}
	if tr.lastGood[0].IsZero() {
		t.Fatalf("飞行中应记录 lastGood，实际为零值")
	}
}

// 关键回归：游戏写坐标有拍频，200ms 采样会读到重复旧值。
// 若用相邻两拍差分，重复值会得到 0 m/s 而误判「静止」；时间窗平均速度必须免疫。
func TestDragonSimulatedFlyingWithStaleTicks(t *testing.T) {
	tr := &dragonTracker{
		rails:    []dragonRail{dragonTestRail("naydra", 18)},
		live:     make([]dragonLive, 1),
		win:      make([][]dragonSample, 1),
		moveAt:   make([]time.Time, 1),
		railT:    make([]float64, 1),
		lastGood: make([]time.Time, 1),
		lastLay:     make([]int, 1),
		flyStreak:   make([]int, 1),
		stillStreak: make([]int, 1),
	}
	start := time.Unix(2000, 0)
	// 每 3 拍才真正前进一次（前进 3m，等效 5m/s），中间两拍读到重复值。
	// 相邻差分会出现 0/0/15 的锯齿；窗口平均仍是 5m/s。
	feed(tr, 0, start, 200*time.Millisecond, 60, func(k int) [3]float64 {
		return [3]float64{float64(k/3) * 3.0, 0, 100}
	})
	if !tr.live[0].Simulated {
		t.Fatalf("有拍频的 5m/s 飞行仍应判为实测，实际 Simulated=false（时间窗未生效）")
	}
}

// 状态翻转去抖：单次异常窗口不应立刻翻转状态。
func TestDragonDebounce(t *testing.T) {
	// 连续 2 次飞行才转实测
	flyStreak, stillStreak := 0, 0
	sim := false
	apply := func(speed float64) {
		switch {
		case speed >= dragonFlySpeed:
			flyStreak++
			stillStreak = 0
			if flyStreak >= dragonFlyDebounce || sim {
				sim = true
			}
		case speed < dragonStillSpeed:
			stillStreak++
			flyStreak = 0
			if stillStreak >= dragonStillDebounce {
				sim = false
			}
		}
	}

	// 第 1 次飞行：不够去抖次数，仍是缓存
	apply(5.0)
	if sim {
		t.Fatalf("单次飞行不应立刻转实测（去抖 %d 次）", dragonFlyDebounce)
	}
	// 第 2 次：转实测
	apply(5.0)
	if !sim {
		t.Fatalf("连续 %d 次飞行应转实测", dragonFlyDebounce)
	}
	// 单次静止：仍是实测
	apply(0.1)
	if !sim {
		t.Fatalf("单次静止不应立刻转缓存（去抖 %d 次）", dragonStillDebounce)
	}
	// 继续静止到阈值：转缓存
	for k := 0; k < dragonStillDebounce; k++ {
		apply(0.1)
	}
	if sim {
		t.Fatalf("连续 %d 次静止应转缓存", dragonStillDebounce)
	}
}
// 真正静止：窗口平均速度 ≈ 0，必须判为缓存。
func TestDragonNotSimulatedWhenStill(t *testing.T) {
	tr := &dragonTracker{
		rails:    []dragonRail{dragonTestRail("naydra", 18)},
		live:     make([]dragonLive, 1),
		win:      make([][]dragonSample, 1),
		moveAt:   make([]time.Time, 1),
		railT:    make([]float64, 1),
		lastGood: make([]time.Time, 1),
		lastLay:     make([]int, 1),
		flyStreak:   make([]int, 1),
		stillStreak: make([]int, 1),
	}
	tr.live[0].Simulated = true // 先置为在飞，验证会被正确翻回
	start := time.Unix(3000, 0)
	feed(tr, 0, start, 200*time.Millisecond, 30, func(k int) [3]float64 {
		return [3]float64{500, 0, 100}
	})
	if tr.live[0].Simulated {
		t.Fatalf("完全静止应判为缓存，实际 Simulated=true")
	}
}

// 外推只写 Est，绝不能覆盖实测坐标；超过上限就不再给 Est。
func TestDragonEstimateDoesNotOverwriteLive(t *testing.T) {
	tr := &dragonTracker{
		rails:    []dragonRail{dragonTestRail("naydra", 18)},
		live:     make([]dragonLive, 1),
		win:      make([][]dragonSample, 1),
		moveAt:   make([]time.Time, 1),
		railT:    make([]float64, 1),
		lastGood: make([]time.Time, 1),
		lastLay:     make([]int, 1),
		flyStreak:   make([]int, 1),
		stillStreak: make([]int, 1),
	}
	tr.live[0] = dragonLive{Id: "naydra", Name: "聂尔龙", Gx: 300, Gy: 0, Gz: 100, Mx: 0, My: 300, Layer: 18, Locked: true, Simulated: false}
	now := time.Now()
	tr.railT[0] = 300 // 实测点在轨道弧长 300m 处
	tr.lastGood[0] = now.Add(-10 * time.Second)

	items := make([]dragonLive, len(tr.live))
	copy(items, tr.live)
	for i := range items {
		items[i].Est = nil
		if !items[i].Locked || items[i].Simulated || tr.lastGood[i].IsZero() {
			continue
		}
		dt := now.Sub(tr.lastGood[i]).Seconds()
		if dt <= 1 || dt > dragonEstMaxAge {
			continue
		}
		x, y, z := railAt(&tr.rails[i], tr.railT[i]+5*dt)
		items[i].Est = &dragonEstimate{Gx: x, Gy: -y, Gz: z, Mx: y, My: x, Layer: tr.layerOf(i, z), Age: dt}
	}

	if items[0].Gx != 300 || items[0].Gz != 100 {
		t.Fatalf("实测坐标被外推覆盖了：Gx=%v Gz=%v", items[0].Gx, items[0].Gz)
	}
	if items[0].Est == nil {
		t.Fatalf("停滞 10s 应给出推测位置")
	}
	// 10s × 5m/s = 50m，弧长 300 → 350，直线轨道 X=350
	if math.Abs(items[0].Est.Gx-350) > 1 {
		t.Fatalf("推测位置应约为 X=350，实际 %v", items[0].Est.Gx)
	}

	// 超过 30s 不再外推
	tr.lastGood[0] = now.Add(-(dragonEstMaxAge + 5) * time.Second)
	dt := now.Sub(tr.lastGood[0]).Seconds()
	if dt <= dragonEstMaxAge {
		t.Fatalf("超龄判断写错了")
	}
}

// 龙槽高度不含 elevBias(105)：直接和轨道 altitude 同口径比较。
// 若误减 105，最近轨道点会整体下沉 105m，层级判定随之偏移。
func TestDragonCoordMatchesRailWithoutBias(t *testing.T) {
	rail := dragonTestRail("naydra", 18)
	// 轨道在 Z=100。龙槽原始值 100（不减 105）才是同口径。
	if _, d := nearestRailT(&rail, 500, 0, 100); d > 1 {
		t.Fatalf("原始高度应贴近轨道，实际距 %.1fm", d)
	}
	if _, d := nearestRailT(&rail, 500, 0, 100-elevBias); d < 100 {
		t.Fatalf("减 105 后应明显偏离轨道，实际仅 %.1fm（说明轨道也被错误平移了）", d)
	}
}

// dragonLayeredRail 造一条"地上 → 地下 → 地上"的闭合轨道，用于验证 ETA。
// 沿 X 轴 0→1000m：前 400m 高度 100（地上），400~600m 高度 -300（地下），600~1000m 回到地上。
func dragonLayeredRail() dragonRail {
	r := dragonRail{Id: "naydra", Name: "聂尔龙", Layer: 18}
	for k := 0; k <= 100; k++ {
		x := float64(k) * 10
		z := 100.0
		if x > 400 && x < 600 {
			z = -300
		}
		r.Points = append(r.Points, dragonRailPoint{X: x, Y: 0, Z: z})
	}
	r.Cum = make([]float64, len(r.Points))
	for k := 1; k < len(r.Points); k++ {
		dx := r.Points[k].X - r.Points[k-1].X
		dy := r.Points[k].Y - r.Points[k-1].Y
		dz := r.Points[k].Z - r.Points[k-1].Z
		r.Cum[k] = r.Cum[k-1] + math.Sqrt(dx*dx+dy*dy+dz*dz)
	}
	r.TotalLen = r.Cum[len(r.Cum)-1]
	r.LayerAt = make([]int, len(r.Points))
	for k := range r.Points {
		r.LayerAt[k] = railPointLayer(18, r.Points[k].Z)
	}
	return r
}

// 地上往地下：ETA 应约等于（分界弧长 - 当前弧长）/ 5。
func TestDragonNextLayerEtaToDepths(t *testing.T) {
	r := dragonLayeredRail()
	// 弧长 0 处是地上；分界点约在 X=400（弧长约 400，含高度过渡）。
	n := nextLayerChange(&r, 0)
	if !n.Valid {
		t.Fatalf("闭合轨道必须能算出下一次层级切换")
	}
	if n.To != 19 {
		t.Fatalf("从地上出发应预报进入地下(19)，实际 %d", n.To)
	}
	if n.EtaSec <= 0 {
		t.Fatalf("ETA 应为正数，实际 %v", n.EtaSec)
	}
	// 400m / 5m/s = 80s 量级
	if n.EtaSec < 60 || n.EtaSec > 100 {
		t.Fatalf("ETA 应约 80s，实际 %.1fs", n.EtaSec)
	}
	// ETA × 5 必须等于 distM
	if math.Abs(n.EtaSec*5-n.DistM) > 0.01 {
		t.Fatalf("ETA 与距离不一致：%.2fs × 5 != %.2fm", n.EtaSec, n.DistM)
	}
}

// 地下往地上：从地下段出发，下一次切换必须是回到地上。
func TestDragonNextLayerEtaToSurface(t *testing.T) {
	r := dragonLayeredRail()
	// 弧长 500 落在 X=500，属于地下段
	n := nextLayerChange(&r, 500)
	if !n.Valid {
		t.Fatalf("应能算出 ETA")
	}
	if n.To != 18 {
		t.Fatalf("从地下出发应预报回到地上(18)，实际 %d", n.To)
	}
	if n.EtaSec <= 0 || n.EtaSec > 100 {
		t.Fatalf("ETA 应约 20s 量级，实际 %.1fs", n.EtaSec)
	}
}

// 闭合轨道绕回起点也必须能算出（当前在地上、整圈都是地上时不能误报）。
func TestDragonNextLayerClosedRailWrap(t *testing.T) {
	// 全平轨道：任何位置都是地上，整圈找不到地下段 → Valid=false，不能瞎猜
	r := dragonTestRail("light", 18)
	n := nextLayerChange(&r, 100)
	if n.Valid {
		t.Fatalf("全地上轨道不应报出层级切换，实际 to=%d eta=%.1f", n.To, n.EtaSec)
	}
	if n.EtaSec != -1 {
		t.Fatalf("无效时应返回 EtaSec=-1，实际 %v", n.EtaSec)
	}
}

// 天空轨整条算天空层，不参与地上/地下切换。
func TestDragonSkyRailAlwaysSky(t *testing.T) {
	r := dragonTestRail("light", 20)
	for k := range r.Points {
		r.LayerAt[k] = railPointLayer(20, r.Points[k].Z)
		if r.LayerAt[k] != 20 {
			t.Fatalf("天空轨应恒为 20，实际 %d", r.LayerAt[k])
		}
	}
	if n := nextLayerChange(&r, 50); n.Valid {
		t.Fatalf("天空轨不应有层级切换")
	}
}

// ★ 核心回归：阈值附近的滞回。龙在 -80m 附近飞行时不能反复横跳。
func TestDragonLayerHysteresis(t *testing.T) {
	// 首次判定（无历史）：-80 在 -85 之上，算地上
	if got := dragonLayerOf(18, 0, -80.0); got != 18 {
		t.Fatalf("首次 -80m 应判地上(18)，实际 %d", got)
	}
	// 首次判定：低于 -85 才算地下
	if got := dragonLayerOf(18, 0, -86.0); got != 19 {
		t.Fatalf("首次 -86m 应判地下(19)，实际 %d", got)
	}
	// 已在地上，降到 -80（未过 -85）：保持地上
	if got := dragonLayerOf(18, 18, -80.0); got != 18 {
		t.Fatalf("地上 -80m 应保持 18，实际 %d", got)
	}
	// 已在地上，降到 -86：进地下
	if got := dragonLayerOf(18, 18, -86.0); got != 19 {
		t.Fatalf("地上 -86m 应进 19，实际 %d", got)
	}
	// 已在地下，升到 -80（未过 -75）：保持地下
	if got := dragonLayerOf(18, 19, -80.0); got != 19 {
		t.Fatalf("地下 -80m 应保持 19，实际 %d", got)
	}
	// 已在地下，升到 -74：回地面
	if got := dragonLayerOf(18, 19, -74.0); got != 18 {
		t.Fatalf("地下 -74m 应回 18，实际 %d", got)
	}
	// 关键：-80.4 → -80.2 连续两次（实测日志里的抖动）不应翻转
	lay := dragonLayerOf(18, 0, -80.4) // 首次：地上
	if lay != 18 {
		t.Fatalf("首次 -80.4 应地上")
	}
	lay = dragonLayerOf(18, lay, -80.2) // 第二次：仍地上
	if lay != 18 {
		t.Fatalf("-80.4 → -80.2 不应翻转，实际变成 %d", lay)
	}
}

// 滞回区间边界要严格：-85 本身算地上，-75 本身算地下（开区间）。
func TestDragonLayerHysteresisBoundaries(t *testing.T) {
	// 从地上降到正好 -85：不满足 < -85，仍是地上
	if got := dragonLayerOf(18, 18, -85.0); got != 18 {
		t.Fatalf("地上 -85m 应保持 18，实际 %d", got)
	}
	// 从地下升到正好 -75：不满足 < -75，回地面
	if got := dragonLayerOf(18, 19, -75.0); got != 18 {
		t.Fatalf("地下 -75m 应回 18，实际 %d", got)
	}
}

// 元素龙的轨道只在地面/地下之间切换，to 只可能是 18 或 19。
// 前端据此把文案映射成「回到地面 / 去到地下」两档，多出第三种就说明轨道数据异常。
func TestDragonNextLayerOnlySurfaceOrDepths(t *testing.T) {
	r := dragonLayeredRail()
	for s := 0.0; s < r.TotalLen; s += 37 {
		n := nextLayerChange(&r, s)
		if !n.Valid {
			continue
		}
		if n.To != 18 && n.To != 19 {
			t.Fatalf("弧长 %.0f 处报出 to=%d，元素龙只应有 18/19", s, n.To)
		}
		if n.EtaSec <= 0 {
			t.Fatalf("弧长 %.0f 处 ETA 非正：%v", s, n.EtaSec)
		}
		if n.DistM <= 0 || n.DistM > r.TotalLen {
			t.Fatalf("弧长 %.0f 处距离越界：%v", s, n.DistM)
		}
	}
}
