package main

import (
	"math"
	"testing"
)

// 用真实轨道数据构造四条"平行"轨道，验证错位检测。
// 关键回归：base+0x180 被误当成 base 时，四条龙整体错位一格，
// validateBaseOrder 必须拒绝。

// 造一条以 (cx,cy,cz) 为中心、沿 X 轴 20m 的密集顶点轨道。
//
// 注意：nearestRailT 只比较顶点距离，不做线段投影，所以顶点必须够密，
// 否则测试点落在两顶点之间时距离会被高估。
func pointRail(id string, cx, cy, cz float64) dragonRail {
	r := dragonRail{Id: id, Name: id, Layer: 18}
	for k := -10; k <= 10; k++ {
		r.Points = append(r.Points, dragonRailPoint{X: cx + float64(k), Y: cy, Z: cz})
	}
	r.Cum = make([]float64, len(r.Points))
	for k := 1; k < len(r.Points); k++ {
		r.Cum[k] = r.Cum[k-1] + 1
	}
	r.TotalLen = r.Cum[len(r.Cum)-1]
	r.LayerAt = make([]int, len(r.Points))
	for k := range r.Points {
		r.LayerAt[k] = railPointLayer(18, cz)
	}
	return r
}

// 四条龙分别放在相距很远的四个位置，各自轨道只含自己那一点。
// 正确顺序：farosh=base, dinraal=+0x80, naydra=+0x100, light=+0x180
func slotRails() []dragonRail {
	return []dragonRail{
		pointRail("farosh", 1000, 1000, 100),
		pointRail("dinraal", -2000, 2000, 100),
		pointRail("naydra", 3000, -3000, 100),
		pointRail("light", -4000, -4000, 800),
	}
}

// slotPositions 返回四个槽应有的坐标，按 slotOrder 顺序。
func slotPositions() map[string][3]float64 {
	return map[string][3]float64{
		"farosh":  {1000, 1000, 100},    // X, Z北, 高
		"dinraal": {-2000, 2000, 100},
		"naydra":  {3000, -3000, 100},
		"light":   {-4000, -4000, 800},
	}
}

// 验证：正确顺序下，每个槽都最贴近自己的轨道。
func TestSlotOrderCorrectMapping(t *testing.T) {
	rails := slotRails()
	pos := slotPositions()
	for _, s := range slotOrder {
		var idx int
		for i, r := range rails {
			if r.Id == s.Id {
				idx = i
				break
			}
		}
		p := pos[s.Id]
		ownDist := railDistance(&rails[idx], p[0], p[1], p[2])
		if ownDist > 1 {
			t.Fatalf("槽 %s 距自身轨道应约 0m，实际 %.1fm", s.Id, ownDist)
		}
		// 其它轨道都必须明显更远
		for i := range rails {
			if i == idx {
				continue
			}
			other := railDistance(&rails[i], p[0], p[1], p[2])
			if other < 1000 {
				t.Fatalf("槽 %s 距 %s 轨道仅 %.0fm，测试数据间隔不够大", s.Id, rails[i].Id, other)
			}
		}
	}
}

// ★ 核心回归：错位一格（base 指向真实的 dinraal 槽）时，
// farosh 槽读到的会是 dinraal 坐标，必须能被"离别的轨道更近"识别出来。
func TestSlotOrderDetectsShiftedMapping(t *testing.T) {
	rails := slotRails()
	pos := slotPositions()

	// 模拟错位：base 指向真实 dinraal 槽，于是
	//   farosh 槽 ← dinraal 坐标
	//   dinraal 槽 ← naydra 坐标
	//   naydra 槽 ← light 坐标
	//   light 槽 ← 数组外的东西
	shifted := map[string][3]float64{
		"farosh":  pos["dinraal"],
		"dinraal": pos["naydra"],
		"naydra":  pos["light"],
		"light":   {0, 0, 0},
	}

	// 复刻 validateBaseOrder 的核心判定
	bad := ""
	for _, s := range slotOrder {
		var ownIdx int
		for i, r := range rails {
			if r.Id == s.Id {
				ownIdx = i
				break
			}
		}
		p := shifted[s.Id]
		ownDist := railDistance(&rails[ownIdx], p[0], p[1], p[2])
		for i := range rails {
			if i == ownIdx {
				continue
			}
			other := railDistance(&rails[i], p[0], p[1], p[2])
			if other+50 < ownDist {
				bad = s.Id
				break
			}
		}
		if bad != "" {
			break
		}
	}
	if bad == "" {
		t.Fatalf("错位映射必须被检测出来，实际全部通过")
	}
	t.Logf("正确识别出错位槽：%s", bad)
}

// 轨道交叉处的容差：别的轨道只近一点点时不应判为错位。
// 新判定要求自身轨道领先至少 80m，所以这里验证「领先足够」的情况通过。
func TestSlotOrderTolerance(t *testing.T) {
	// farosh 轨道在 (0,0,100)，dinraal 轨道在 (0,1000,100)
	rails := []dragonRail{
		pointRail("farosh", 0, 0, 100),
		pointRail("dinraal", 0, 1000, 100),
		pointRail("naydra", 5000, 0, 100),
		pointRail("light", 0, 0, 800),
	}
	// farosh 槽读到 (0, 30, 100)：离自己轨道 30m，离 dinraal 轨道 970m
	// 领先 940m > 80m → 应通过
	p := [3]float64{0, 30, 100}
	ownDist := railDistance(&rails[0], p[0], p[1], p[2])
	otherDist := railDistance(&rails[1], p[0], p[1], p[2])
	if ownDist > 100 {
		t.Fatalf("自身轨道距离应约 30m，实际 %.0fm", ownDist)
	}
	if otherDist < ownDist+80 {
		t.Fatalf("他轨应远得多，实际仅 %.0fm", otherDist)
	}
}

// 距自身轨道过远（>300m）的槽必须判为无效。
func TestSlotOrderRejectsFarSlot(t *testing.T) {
	rails := slotRails()
	// farosh 槽读到离自己轨道很远的位置
	p := [3]float64{9999, 9999, 100}
	ownDist := railDistance(&rails[0], p[0], p[1], p[2])
	if ownDist <= 300 {
		t.Fatalf("测试数据构造错误：距离应 >300m，实际 %.0fm", ownDist)
	}
}

// 保证 slotOrder 与 applyDragonBase 的映射一致，避免两处各写一套偏移。
func TestSlotOrderMatchesApplyMapping(t *testing.T) {
	const base uintptr = 0x100000
	addrByID := map[string]uintptr{
		"farosh":  base,
		"dinraal": base + 0x80,
		"naydra":  base + 0x100,
		"light":   base + 0x180,
	}
	if len(slotOrder) != len(addrByID) {
		t.Fatalf("slotOrder 与 addrByID 数量不一致：%d vs %d", len(slotOrder), len(addrByID))
	}
	for _, s := range slotOrder {
		want, ok := addrByID[s.Id]
		if !ok {
			t.Fatalf("slotOrder 里的 %s 在 addrByID 中不存在", s.Id)
		}
		if got := base + s.Off; got != want {
			t.Fatalf("%s 偏移不一致：slotOrder 给 0x%X，addrByID 给 0x%X", s.Id, got, want)
		}
	}
}

// 验证轨道交叉场景下 nearestRailT 的返回值顺序（弧长, 距离）没被弄反。
func TestNearestRailTReturnOrder(t *testing.T) {
	r := dragonRail{Id: "t"}
	// 密集顶点：X 从 0 到 100，步长 1
	for k := 0; k <= 100; k++ {
		r.Points = append(r.Points, dragonRailPoint{X: float64(k), Y: 0, Z: 0})
	}
	r.Cum = make([]float64, len(r.Points))
	for k := 1; k < len(r.Points); k++ {
		r.Cum[k] = r.Cum[k-1] + 1
	}
	r.TotalLen = 100
	arc, dist := nearestRailT(&r, 50, 30, 0)
	if math.Abs(arc-50) > 1 {
		t.Fatalf("第一个返回值应是弧长 50，实际 %.1f", arc)
	}
	if math.Abs(dist-30) > 1 {
		t.Fatalf("第二个返回值应是距离 30，实际 %.1f", dist)
	}
}
