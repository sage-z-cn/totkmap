package main

import (
	"testing"
)

func TestLayerOf(t *testing.T) {
	loadSkyData()
	if !heightmapLoaded {
		t.Logf("Warning: heightmap_downsampled.bin not loaded (check path)")
	} else {
		t.Logf("heightmap_downsampled.bin loaded successfully")
	}

	// 1. 普通海拉鲁平原 (监视堡垒附近: X=-250, Z=-150 -> gx=-250, gy=150, gz=120)
	l1 := layerOf(-250, 150, 120)
	if l1 != 18 {
		t.Errorf("Surface plain expected 18, got %d", l1)
	}

	// 2. 井底测试 (负海拔: X=-250, Z=-150, gz=-95.0 -> gx=-250, gy=150, gz=-95)
	l2 := layerOf(-250, 150, -95)
	if l2 != 18 {
		t.Errorf("Well bottom (gz=-95) expected 18, got %d (BUG REGRESSION!)", l2)
	}

	// 3. 地底中央大废矿 (X=-800, Z=1900, gz=-480 -> gx=-800, gy=-1900, gz=-480)
	l3 := layerOf(-800, -1900, -480)
	if l3 != 19 {
		t.Errorf("Depths mine expected 19, got %d", l3)
	}

	// 4. 天空初始空岛 (X=450, Z=1400, gz=1500 -> gx=450, gy=-1400, gz=1500)
	l4 := layerOf(450, -1400, 1500)
	if l4 != 20 {
		t.Errorf("Sky island expected 20, got %d", l4)
	}

	// 5. 格鲁德雪山高海拔攀爬 (X=-3900, Z=1200, gz=650 -> gx=-3900, gy=-1200, gz=650)
	// 原 Bug: 爬雪山未到山顶误切天空 20；修复后必须稳定留在地上 18
	l5 := layerOf(-3900, -1200, 650)
	if l5 != 18 {
		t.Errorf("Gerudo snow mountain climbing (gz=650) expected 18, got %d", l5)
	}

	// 6. 海布拉雪山高海拔攀爬 (X=-3500, Z=-3100, gz=550 -> gx=-3500, gy=3100, gz=550)
	l6 := layerOf(-3500, 3100, 550)
	if l6 != 18 {
		t.Errorf("Hebra snow mountain climbing (gz=550) expected 18, got %d", l6)
	}
}

// TestSkyAscendNoFlip 天空神庙起飞后继续爬升，必须一路保持天空 20。
// 原 Bug: 空岛格内上限为 sMax+200，换载具再爬约 200m 就被判回地上 18，
// 前端防抖约 1.8s 后自动切回地上地图。
func TestSkyAscendNoFlip(t *testing.T) {
	loadSkyData()
	if !heightmapLoaded {
		t.Fatalf("heightmap_downsampled.bin not loaded, cannot run")
	}

	// 天空神庙实测坐标（古库夫奇神庙，h=1409），垂直爬升 2500m。
	const gx, gy, gz = 25.07, -1503.6, 1408.8

	prev := 20
	for dh := 0; dh <= 2500; dh += 50 {
		h := gz + float32(dh)
		got := layerOfFrom(gx, gy, h, prev)
		if got != 20 {
			t.Fatalf("ascending from sky shrine: +%dm (h=%.0f) expected 20, got %d", dh, h, got)
		}
		prev = got
	}
}

// TestSkyGapKeepSky 空岛之间的间隙（200m 栅格无空岛数据）高空飞行必须保持天空。
// 原 Bug: 该情形无任何分支命中，直接落到 return 18。
func TestSkyGapKeepSky(t *testing.T) {
	loadSkyData()
	if !heightmapLoaded {
		t.Fatalf("heightmap_downsampled.bin not loaded, cannot run")
	}

	// 天空神庙以东 1200m 处为无空岛数据的间隙格。
	const gx, gy = 1225.07, -1503.6

	if got := layerOfFrom(gx, gy, 1408.8, 20); got != 20 {
		t.Errorf("sky gap at h=1409 with prev=20 expected 20, got %d", got)
	}
}

// TestSkyExitHysteresis 滞回：已在天上时下界下移，未在天上时不放宽。
// 同一高度在两种历史下可以判定不同，这是滞回带的设计意图。
func TestSkyExitHysteresis(t *testing.T) {
	loadSkyData()
	if !heightmapLoaded {
		t.Fatalf("heightmap_downsampled.bin not loaded, cannot run")
	}

	// 找一个「从地面进入」应判 18 的高度：略低于 400m 的平原上空。
	const gx, gy, gz = -250, 150, 320.0

	if got := layerOfFrom(gx, gy, gz, 18); got != 18 {
		t.Errorf("h=320 with prev=18 expected 18, got %d", got)
	}
}

// TestGroundStaysGround 全量地表标点稳态必须留在地表，防止滞回或邻域最大值
// 把雪山/高原误判成天空（cf26f696 修过的回归）。
func TestGroundStaysGround(t *testing.T) {
	loadSkyData()
	if !heightmapLoaded {
		t.Fatalf("heightmap_downsampled.bin not loaded, cannot run")
	}
	if len(allMarkers3D) == 0 {
		t.Skip("markers.js not loaded, skip")
	}

	// 基线：现有数据里有 1 个地表标点（大师之剑之枪 z=648）本身就落在空岛栅格
	// 区间内，改动前后的判定都是天空 20，属 markers.js 的坐标问题，与本逻辑无关。
	// 这里只钉住「不得比基线更差」，新增回归会让本测试失败。
	const groundMisclassBaseline = 1

	bad := 0
	for _, m := range allMarkers3D {
		if m.Layer != 18 {
			continue
		}
		prev := 18
		var got int
		for i := 0; i < 4; i++ {
			got = layerOfFrom(m.X, -m.Z, m.H, prev)
			prev = got
		}
		if got != 18 {
			bad++
		}
	}
	if bad > groundMisclassBaseline {
		t.Errorf("%d surface markers misclassified away from layer 18 (baseline %d)",
			bad, groundMisclassBaseline)
	}
}

