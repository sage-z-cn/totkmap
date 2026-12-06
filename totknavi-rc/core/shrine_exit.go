// shrine_exit.go — 神庙锁定（Shrine Hold）的出庙判定。
//
// 背景（2026-11-15 实测）：从天空进入空岛神庙后，地图会跳到地下层。根因不是
// 判层算法，而是神庙锁定被一次「残影锁」打穿：
//
//	[shrine] 进入神庙 -> 锁定大门入口 (-3867.0, 2673.5, 703.3)   ← 天空，正确
//	[scan]   命中 0x16AE2E934 hud=(-1439.1, -2005.2, -674.3)     ← 地底旧值
//	[lock]   [LEVEL-2 扫描降级] 扫描锁定 (-1439.1, -2005.2, -674.3)
//	[shrine] 离开神庙试炼场 -> 恢复大世界追踪 (-1439.1, -2005.2, -674.3)
//
// 旧判定只看坐标量级（|x|<400 & |y|<400 & |z|<800）。残影坐标 X=-1439 超出该
// 范围，于是被当成「已经离开神庙」，锁定的天空入口坐标被丢弃，判层随之落到
// 地下 19。
//
// 新判定的依据：TOTK 的出庙只有两种方式——走出大门（回到入口附近），或传送到
// 神庙/鸟望台（落在地标附近）。玩家不可能从神庙内部「走」到几公里外。因此
// 远离入口且不在任何地标的坐标，只可能是锁错了地址，必须丢弃而不是据此出庙。

package main

import "fmt"

// shrineExitKind 出庙判定的三种结论。
type shrineExitKind int

const (
	// shrineExitStay 仍在神庙内（或数据不可信但不足以判定出庙）：继续钉住入口。
	shrineExitStay shrineExitKind = iota
	// shrineExitOK 可信出庙：回到大门，或传送到了地标。
	shrineExitOK
	// shrineExitBogus 残影锁：坐标远离入口且不在任何地标，只可能是锁错了地址。
	shrineExitBogus
)

// shrineExitFarM 距入口超过此距离且不在任何地标，即判为残影锁。
// 取值依据：神庙内部为局部坐标系（|x|<400 & |y|<400 & |z|<800），玩家在庙内
// 不可能产生几百米以上的真实位移；而正常出庙（回到门口/传送）都会落在地标
// 附近，不会触发本分支。
const shrineExitFarM = 500.0

// classifyShrineExit 判定神庙锁定期间读到的坐标是否意味着出庙。
// entrance 为进庙时锁定的入口坐标（hud 序），cur 为本拍读到的坐标。
func classifyShrineExit(cur, entrance [3]float32) (shrineExitKind, string) {
	d := dist3(cur, entrance)

	// 回到大门附近：走出神庙的正常路径。
	if d < 35.0 {
		return shrineExitOK, "回到大门入口"
	}

	// 落在神庙或鸟望台附近：传送出庙的正常路径。
	if name, _ := nearestShrine(cur); name != "" {
		return shrineExitOK, "传送到神庙 " + name
	}
	if name, _ := nearestTower(cur); name != "" {
		return shrineExitOK, "传送到鸟望台 " + name
	}

	// 仍是神庙内部局部尺度：还在庙里。
	if isShrineScale(cur) {
		return shrineExitStay, "仍在神庙内部坐标系"
	}

	// 远离入口、不在任何地标、又不是局部尺度：只可能是锁错了地址。
	if d > shrineExitFarM {
		return shrineExitBogus, fmt.Sprintf("(%.1f, %.1f, %.1f) 距入口 %.0fm", cur[0], cur[1], cur[2], d)
	}

	// 大门与局部尺度之间的灰区：数据可疑但不足以判定出庙，继续钉住入口。
	return shrineExitStay, "坐标可疑，保持锁定"
}
