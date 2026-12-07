// dragon_tracker.go — 龙的实时坐标追踪（内存直读 + 轨道匹配）。
//
// 机制（2026-11-14 实机验证）：
//   - 龙在玩家附近时，PC 重编译版会把坐标以 5.00 m/s 沿轨道更新；
//   - 龙在远处时不模拟，内存里只有静态缓存；
//   - 因此启动时用两次宽扫描（全用户空间）找"2 秒内位移约 10m 且贴近轨道"的
//     坐标锁定为龙地址，之后 200ms 直读；坐标静止时标记 Simulated=false。
//
// 坐标口径与 /pos 一致：gx=X 东、gy=-Y北、gz=真实高度；
// mx,my = (-gy, gx) = (Y北, X东)，即 Leaflet latlng。
package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type dragonLive struct {
	Id        string  `json:"id"`
	Name      string  `json:"name"`
	Gx        float64 `json:"gx"`
	Gy        float64 `json:"gy"`
	Gz        float64 `json:"gz"`
	Mx        float64 `json:"mx"`
	My        float64 `json:"my"`
	Layer     int     `json:"layer"`
	Simulated bool    `json:"simulated"`
	Locked    bool    `json:"locked"`
	Updated   int64   `json:"updated"`
	// IdleSec 该坐标已静止多少秒（0 = 正在移动）。前端据此标注「最后实测 N 秒前」。
	IdleSec float64 `json:"idleSec"`
	// Est 沿轨道外推的推测位置，只在实测已停滞、且停滞时长仍可推时才有值。
	// 绝不覆盖 Gx/Gy/Gz —— 那三个字段永远代表最后一次实测坐标。
	Est *dragonEstimate `json:"est,omitempty"`
	// Next 下一次层级切换的预报（还有多久下潜 / 回到地面）。
	Next *dragonNext `json:"next,omitempty"`
}

// dragonEstimate 推测位置（按 5m/s 沿轨道前进）。误差随时间线性放大，只作参考。
type dragonEstimate struct {
	Gx    float64 `json:"gx"`
	Gy    float64 `json:"gy"`
	Gz    float64 `json:"gz"`
	Mx    float64 `json:"mx"`
	My    float64 `json:"my"`
	Layer int     `json:"layer"`
	Age   float64 `json:"age"`
}

// dragonSample 是判定窗口里的一个采样点（世界坐标 + 采样时刻）。
type dragonSample struct {
	t       time.Time
	x, y, z float64
}

// ---- 龙追踪日志 ----
//
// 默认只输出「状态变更」类事件（扫描结果汇总、锁定/失效、simulated 翻转、层级切换），
// 不再每 60 秒刷 4 行扫描进度。排查时用 --dragon-debug 打开逐拍明细。
var dragonDebug bool

func dragonLogf(format string, args ...any) {
	fmt.Printf("  [dragon] "+format+"\n", args...)
}

func dragonDebugf(format string, args ...any) {
	if !dragonDebug {
		return
	}
	fmt.Printf("  [dragon:dbg] "+format+"\n", args...)
}

// railPointLayer 与 tracker.layerOf 同口径：天空轨整条算 20，其余按真实高度判地下。
// railPointLayer 标注轨道采样点所属层级。
//
// 这是**离线**标注（加载轨道时逐点算一次），没有「上一次状态」可用，
// 所以按几何分界 -80m 单点判定。运行时判定走 dragonLayerOf，那里带滞回，
// 两者分界一致（-80 在滞回区 -85~-75 内），不会互相矛盾。
func railPointLayer(railLayer int, gz float64) int {
	if railLayer == 20 {
		return 20
	}
	if gz < -80 {
		return 19
	}
	return 18
}

// dragonNext 描述「下一次层级切换」的预报。
type dragonNext struct {
	// To 目标层级：18 回到地面 / 19 进入地下。
	To int `json:"to"`
	// EtaSec 预计多少秒后发生；<0 表示无法估算（轨道不闭合或已到末端）。
	EtaSec float64 `json:"etaSec"`
	// DistM 沿轨道还有多少米。
	DistM float64 `json:"distM"`
	// Valid 是否有可信估算。
	Valid bool `json:"valid"`
}

// nextLayerChange 从弧长 s0 起沿轨道前推，找第一次层级变化。
//
// 龙以恒定 5m/s 沿轨道单向飞行，所以「还有多久下潜/回到地面」就是
// 「到下一个层级分界的弧长差 ÷ 5」。轨道闭合时绕一圈必能找到，不闭合且已到
// 末端则返回 Valid=false，由前端显示「未知」而不是瞎猜。
func nextLayerChange(r *dragonRail, s0 float64) dragonNext {
	if len(r.Points) == 0 || r.TotalLen <= 0 || len(r.LayerAt) == 0 {
		return dragonNext{Valid: false, EtaSec: -1}
	}
	s := math.Mod(s0, r.TotalLen)
	if s < 0 {
		s += r.TotalLen
	}
	cur := r.layerOfArc(s)
	// 从当前弧长往后逐段找第一个不同层级
	const step = 5.0 // 5m 步长，足够精确且一圈最多 2000 步
	dist := 0.0
	for dist < r.TotalLen {
		dist += step
		probe := s + dist
		if probe >= r.TotalLen {
			probe -= r.TotalLen
		}
		if r.layerOfArc(probe) != cur {
			return dragonNext{
				To:     r.layerOfArc(probe),
				EtaSec: dist / 5.0,
				DistM:  dist,
				Valid:  true,
			}
		}
	}
	return dragonNext{Valid: false, EtaSec: -1}
}

// layerOfArc 返回轨道弧长 s 处的层级（按最近的采样点取 LayerAt）。
func (r *dragonRail) layerOfArc(s float64) int {
	if len(r.LayerAt) == 0 {
		return r.Layer
	}
	i := sort.SearchFloat64s(r.Cum, s)
	if i >= len(r.Cum) {
		i = len(r.Cum) - 1
	}
	if i < 0 {
		i = 0
	}
	return r.LayerAt[i]
}

const (
	// 判定窗口：用 ≥1s 的基线算平均速度。单拍差分会被游戏写坐标的拍频骗到
	// （读到未更新的旧值 → 瞬时速度 0 → 误判缓存），1s 基线足以抹平。
	dragonWinMax = 3 * time.Second
	dragonWinMin = 1 * time.Second
	// 平均速度门槛（m/s）。龙恒定 5.00 m/s。
	dragonFlySpeed   = 2.0
	dragonStillSpeed = 0.5
	// 外推上限。龙按 5m/s 匀速飞，30s 才 150m；再往上就不是「匀速沿轨道」能解释的，
	// 硬推会把点甩到轨道另一头，比不推更误导。
	dragonEstMaxAge = 30.0
	// 状态翻转去抖：连续 N 次判定一致才真的翻转。
	// 游戏写龙坐标是突发式的（一段不动、再一次性补几拍），单次窗口速度会剧烈波动，
	// 不去抖的话四条龙会在 实测↔缓存 之间每几秒翻一次，前端图标跟着闪。
	dragonFlyDebounce   = 2
	dragonStillDebounce = 3
)

type dragonTracker struct {
	mu       sync.RWMutex
	rails    []dragonRail
	live     []dragonLive
	addrs    []uintptr
	// curBase 是当前正在使用的数组基址（applyDragonBase 写入时记录）。
	// 0 表示还没找到可信基址，此时才需要整轮宽扫描。
	curBase  uintptr
	win      [][]dragonSample
	last     [][3]float64
	lastT    []time.Time
	moveAt   []time.Time
	railT    []float64
	lastGood []time.Time
	lastLay  []int
	flyStreak   []int
	stillStreak []int
	scanning bool
}

// simWord 把 simulated 布尔值翻成日志用词。
func simWord(v bool) string {
	if v {
		return "实测"
	}
	return "缓存"
}

var dragonTrk *dragonTracker

// dragonStop 取消当前龙追踪循环（重连/换进程时先停旧的）。
var dragonStop context.CancelFunc

// stopDragonTracker 停掉正在运行的龙追踪循环。
func stopDragonTracker() {
	if dragonStop != nil {
		dragonStop()
		dragonStop = nil
	}
}

// dragonBlocks 返回全用户空间已提交可读块（龙坐标不一定在主堆 1GB 范围内）。
func dragonBlocks(p Platform) []MemBlock {
	if plat, ok := p.(*totkpcPlatform); ok {
		return plat.blocksAll(0.0625)
	}
	return p.Blocks(0.0625)
}

func startDragonTracker(p Platform, appRoot string, fixedBase uintptr) {
	rails, path, err := loadDragonRails(appRoot)
	if err != nil {
		dragonLogf("轨道数据加载失败：%v", err)
		return
	}
	dragonLogf("轨道数据：%s", path)
	stopDragonTracker()
	ctx, cancel := context.WithCancel(context.Background())
	dragonStop = cancel
	t := &dragonTracker{
		rails:    rails,
		live:     make([]dragonLive, len(rails)),
		addrs:    make([]uintptr, len(rails)),
		win:      make([][]dragonSample, len(rails)),
		last:     make([][3]float64, len(rails)),
		lastT:    make([]time.Time, len(rails)),
		moveAt:   make([]time.Time, len(rails)),
		railT:    make([]float64, len(rails)),
		lastGood: make([]time.Time, len(rails)),
		lastLay:  make([]int, len(rails)),
		flyStreak:   make([]int, len(rails)),
		stillStreak: make([]int, len(rails)),
	}
	for i, r := range rails {
		t.live[i] = dragonLive{Id: r.Id, Name: r.Name, Layer: r.Layer}
	}
	dragonTrk = t
	if fixedBase == 0 {
		fixedBase = readDragonBase()
	}
	if fixedBase != 0 {
		// 缓存的基址也可能错位（旧版本写进去的 +0x180 偏移）。启动时先校验，
		// 不通过就当没有缓存，让 scanOnce 重新找。
		if validateBaseOrder(p, rails, fixedBase) {
			applyDragonBase(t, fixedBase)
			dragonLogf("使用缓存的数组基址 0x%X（已通过轨道校验）", fixedBase)
		} else {
			dragonLogf("★缓存基址 0x%X 未通过轨道校验（可能已错位），丢弃并重新扫描", fixedBase)
			_ = os.Remove(dragonBasePath())
		}
	}
	go t.readLoop(ctx, p)
	go func() {
		t.scanOnce(p)
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				t.scanOnce(p)
			}
		}
	}()
}

func dragonBasePath() string {
	exe, err := os.Executable()
	if err != nil {
		return "dragon_base.txt"
	}
	return filepath.Join(filepath.Dir(exe), "dragon_base.txt")
}

func readDragonBase() uintptr {
	b, err := os.ReadFile(dragonBasePath())
	if err != nil {
		return 0
	}
	s := strings.TrimSpace(string(b))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	v, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return 0
	}
	return uintptr(v)
}

func writeDragonBase(base uintptr) {
	_ = os.WriteFile(dragonBasePath(), []byte(fmt.Sprintf("0x%X\n", base)), 0o644)
}

// applyDragonBase 按固定 0x80 步长把四个槽映射到四条龙。
//
// ★ 顺序来自实测（2026-12-07）：base=farosh, +0x80=dinraal, +0x100=naydra, +0x180=light。
// 这个顺序本身不写进数据，所以必须靠 validateBaseOrder 校验，不能假定。
func applyDragonBase(t *dragonTracker, base uintptr) {
	addrByID := map[string]uintptr{
		"farosh":  base,
		"dinraal": base + 0x80,
		"naydra":  base + 0x100,
		"light":   base + 0x180,
	}
	for i := range t.rails {
		if a, ok := addrByID[t.rails[i].Id]; ok {
			t.addrs[i] = a
			t.live[i].Locked = true
		}
	}
	t.curBase = base
}

// slotOrder 是数组内四个槽相对基址的偏移，按实测顺序。
var slotOrder = []struct {
	Id  string
	Off uintptr
}{
	{"farosh", 0x000},
	{"dinraal", 0x080},
	{"naydra", 0x100},
	{"light", 0x180},
}

// validateBaseOrder 校验「基址处的四个槽是否各归其位」。
//
// 为什么必须有这一步：scanOnce 找四元组时只检查「addr 之后三个位置也在移动」，
// 而数组前后都有其它运动对象（玩家、NPC、特效），所以 base、base+0x80、
// base+0x100、base+0x180 都可能满足条件 —— map 遍历顺序随机，于是基址在
// 这几个偏移之间来回翻，四条龙整体错位（费罗龙显示白龙坐标就是这个原因）。
//
// 判定依据是轨道：每条龙只可能在自己那条轨道附近。把槽读到的坐标分别与
// 四条轨道求最近距离，只有「每个槽都最贴近它自己那条轨道」才算正确顺序。
// 允许 ±tolerance 的错配余量，避免轨道交叉处误判。
func validateBaseOrder(p Platform, rails []dragonRail, base uintptr) bool {
	if base == 0 || len(rails) != len(slotOrder) {
		return false
	}
	// 轨道 id → 下标
	railIdx := make(map[string]int, len(rails))
	for i, r := range rails {
		railIdx[r.Id] = i
	}

	type slotPos struct {
		Id  string
		Pos [3]float64 // X, Z北, 高度
		OK  bool
	}
	slots := make([]slotPos, 0, len(slotOrder))
	for _, s := range slotOrder {
		buf := readMem(p.Handle(), base+s.Off, 12)
		if len(buf) < 12 {
			return false
		}
		x := math.Float32frombits(uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16 | uint32(buf[3])<<24)
		zs := math.Float32frombits(uint32(buf[4]) | uint32(buf[5])<<8 | uint32(buf[6])<<16 | uint32(buf[7])<<24)
		yn := math.Float32frombits(uint32(buf[8]) | uint32(buf[9])<<8 | uint32(buf[10])<<16 | uint32(buf[11])<<24)
		sp := slotPos{Id: s.Id}
		if ptkCoordOK(x, zs, yn) {
			sp.Pos = [3]float64{float64(x), float64(yn), float64(zs)}
			sp.OK = true
		}
		slots = append(slots, sp)
	}

	// 每个槽：算到四条轨道的最短距离，检查最近的那条是不是它自己。
	//
	// 判定要比「不比别人差 50m」更严：错位映射的本质是整体平移一格，
	// 平移后某个槽恰好落在两条轨道交叉区时，只差几十米就能蒙混过关。
	// 所以要求「自身轨道必须是唯一最近的那条」，并且领先幅度足够大。
	const minLead = 80.0 // 自身轨道必须比最近的他轨再近至少 80m
	for _, sp := range slots {
		if !sp.OK {
			return false
		}
		ownIdx, ok := railIdx[sp.Id]
		if !ok {
			return false
		}
		ownDist := railDistance(&rails[ownIdx], sp.Pos[0], sp.Pos[1], sp.Pos[2])

		// 距离自身轨道过远 → 坐标是垃圾或已失效
		if ownDist > 300 {
			dragonDebugf("校验失败：槽 %s 距自身轨道 %.0fm（>300m）", sp.Id, ownDist)
			return false
		}

		// 有没有别的轨道比它自己那条还近（或差距不够大）？
		for i := range rails {
			if i == ownIdx {
				continue
			}
			otherDist := railDistance(&rails[i], sp.Pos[0], sp.Pos[1], sp.Pos[2])
			if otherDist < ownDist+minLead {
				dragonDebugf("校验失败：槽 %s 距自身轨道 %.0fm，但距 %s 轨道仅 %.0fm（领先不足 %.0fm）",
					sp.Id, ownDist, rails[i].Id, otherDist, minLead)
				return false
			}
		}
	}
	return true
}

// addrOf 按龙 id 从地址表里取对应地址，仅用于日志。
//
// ★ addrs 的下标跟着 rails 顺序（由 JSON items 顺序决定），不是 slotOrder 顺序。
// 早先版本用 slotOrder 下标索引 addrs，日志里打印出的是别的龙的地址，
// 看起来像「整体平移」，实际只是日志错位。这里必须传 rails 才能正确对应。
func addrOf(addrs []uintptr, rails []dragonRail, id string) uintptr {
	for i, r := range rails {
		if r.Id == id && i < len(addrs) {
			return addrs[i]
		}
	}
	return 0
}

// scanOnce 宽扫描两次，按"2 秒位移约 10m + 距轨道 <100m"锁定每条龙的地址。
func (t *dragonTracker) scanOnce(p Platform) {
	t.mu.Lock()
	if t.scanning {
		t.mu.Unlock()
		return
	}
	t.scanning = true
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.scanning = false
		t.mu.Unlock()
	}()

	blks := dragonBlocks(p)

	// ★ 先验证当前正在用的基址：若仍能通过轨道校验，本轮直接跳过整轮宽扫描。
	// 宽扫描要 10~15 秒、扫 2GB，且两次扫描之间内存块列表会变，同一地址不一定
	// 两趟都出现 —— 正确基址可能整轮都不在候选里，于是退到不可靠的逐条兜底，
	// 锁到碰巧路过轨道的其它对象上。既然已有可信基址，就没必要每 60 秒重扫。
	t.mu.RLock()
	curBase := t.curBase
	t.mu.RUnlock()
	if curBase != 0 && validateBaseOrder(p, t.rails, curBase) {
		dragonDebugf("当前基址 0x%X 校验通过，本轮跳过扫描", curBase)
		return
	}

	totalMB := 0.0
	for _, b := range blks {
		totalMB += float64(b.Size) / 1048576.0
	}
	grid := buildRailGrid(t.rails, 100)
	t0 := time.Now()
	first := scanWideCoords(p.Handle(), blks, grid, 600)
	t1 := time.Now()
	time.Sleep(2 * time.Second)
	second := scanWideCoords(p.Handle(), blks, grid, 600)
	t2 := time.Now()
	// 扫描进度默认不打：每 60 秒 4 行会把真正有用的状态变更淹没。
	// 排查扫描本身的问题时用 --dragon-debug。
	dragonDebugf("宽扫描 %d 块 / %.0fMB，%.1fs+%.1fs：候选 %d / %d",
		len(blks), totalMB, t1.Sub(t0).Seconds(), t2.Sub(t1).Seconds(), len(first), len(second))

	// 两次扫描同一地址的时间差：取两趟扫描中点的间隔，而不是固定假设 2 秒。
	// 单趟扫描本身要 5~8 秒，两趟中点的实际间隔是 7~10 秒，龙走 35~50m。
	// 早先版本写死「30~60m」，在块列表稳定的轮次里成立，
	// 但块列表一变（同一地址在两趟里的读取时刻差拉大）就会漏判。
	best := make([]float64, len(t.rails))
	for i := range best {
		best[i] = math.MaxFloat64
	}
	found := make([]uintptr, len(t.rails))
	moveSet := make(map[uintptr]bool)
	for addr, a := range first {
		b, ok := second[addr]
		if !ok {
			continue
		}
		dx, dy, dz := b.X-a.X, b.Y-a.Y, b.Z-a.Z
		d := math.Sqrt(dx*dx + dy*dy + dz*dz)
		// 龙恒定 5m/s。位移门槛按「至少 1m、最多 60m」放宽：
		// 两次扫描间隔至少 2 秒 → 至少 10m；但地址若在两趟间被重写，
		// 实际位移可能远超 60m。这里只要求「在动」，轨道距离与顺序校验才是主要判据。
		if d < 1 || d > 200 {
			continue
		}
		moveSet[addr] = true
		// 兜底候选排除局部坐标系（X 接近 0 的缓存/特效坐标）。
		if math.Abs(b.X) < 200 {
			continue
		}
		ri := b.Rail
		rd := b.Dist
		// 100m 而不是 300m：逐条兜底只按「距轨道最近」选，门槛越松越容易锁到
		// 数组外的无关运动对象（实测 300m 时锁到了坐标恒定的垃圾地址，
		// 表现为龙位置不动或乱跳）。轨道采样间距约 58m，100m 已足够覆盖。
		if rd > 100 {
			continue
		}
		if rd < best[ri] {
			best[ri] = rd
			found[ri] = addr
		}
	}

	// 优先：四条龙在同一个 0x80 步长数组里。
	//
	// ★ 这里不能"找到第一个就 break"。数组前后都有别的运动对象，导致
	// base、base+0x80、base+0x100、base+0x180 都可能满足「后面三个也在动」，
	// 而 map 遍历顺序随机 → 基址每次扫描可能落在不同偏移上，四条龙整体错位。
	// 所以收集所有候选，逐个用轨道校验，只有「四个槽各归其位」的才算数。
	var candidates []uintptr
	for addr := range moveSet {
		if moveSet[addr+0x80] && moveSet[addr+0x100] && moveSet[addr+0x180] {
			candidates = append(candidates, addr)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })

	var arrayBase uintptr
	for _, cand := range candidates {
		if validateBaseOrder(p, t.rails, cand) {
			arrayBase = cand
			break
		}
		dragonDebugf("候选基址 0x%X 未通过轨道校验（四槽未各归其位）", cand)
	}
	if len(candidates) > 0 && arrayBase == 0 {
		dragonLogf("★找到 %d 个四元组候选，但没有一个通过轨道校验，本轮不采用", len(candidates))
	}

	if arrayBase != 0 {
		// 缓存基址若仍能通过轨道校验，优先沿用，避免无谓的地址漂移。
		if cached := readDragonBase(); cached != 0 && cached != arrayBase && validateBaseOrder(p, t.rails, cached) {
			dragonDebugf("缓存基址 0x%X 校验通过，忽略新数组 0x%X", cached, arrayBase)
			return
		}
		t.mu.Lock()
		prevAddrs := make([]uintptr, len(t.addrs))
		copy(prevAddrs, t.addrs)
		applyDragonBase(t, arrayBase)
		t.mu.Unlock()
		writeDragonBase(arrayBase)

		// 判断映射是否真的变了：逐条比对，不能只看 addrs[0]
		// （addrs 下标跟 rails 顺序，rails[0] 未必是 farosh）。
		changed := false
		for i := range t.addrs {
			if prevAddrs[i] != t.addrs[i] {
				changed = true
				break
			}
		}
		if changed {
			prevFarosh := addrOf(prevAddrs, t.rails, "farosh")
			if prevFarosh == 0 {
				dragonLogf("数组基址 0x%X（0x80 步长，四槽已通过轨道校验）", arrayBase)
			} else {
				dragonLogf("★数组基址变更 0x%X → 0x%X（已通过轨道校验）旧映射: farosh=0x%X dinraal=0x%X naydra=0x%X light=0x%X",
					prevFarosh, arrayBase,
					prevFarosh, addrOf(prevAddrs, t.rails, "dinraal"),
					addrOf(prevAddrs, t.rails, "naydra"), addrOf(prevAddrs, t.rails, "light"))
			}
		} else {
			dragonDebugf("数组基址 0x%X 校验通过且映射未变", arrayBase)
		}
		return
	}

	// 逐条兜底：只在「这条龙从未锁定过」时使用。
	//
	// ★ 为什么不给已锁定的龙换地址：逐条兜底只按「距轨道最近」选，无法区分
	// 真身和碰巧路过的其它运动对象（实测 0x16614DD70 距费罗龙轨道仅 35.6m，
	// 却是别的实体，锁定后位置单拍跳 1447m）。四元组找不到时宁可保持原地址，
	// 让 readOnce 继续读已知地址——地址真失效了，readOnce 会记非法坐标日志。
	t.mu.Lock()
	locked := 0
	for i := range found {
		if found[i] == 0 {
			continue
		}
		// 已经锁定过的龙不换地址。
		if t.addrs[i] != 0 {
			continue
		}
		// 锁定前验证该地址能读出合法坐标（宽扫描的候选可能随后失效）。
		buf := readMem(p.Handle(), found[i], 12)
		if len(buf) < 12 {
			continue
		}
		x := math.Float32frombits(uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16 | uint32(buf[3])<<24)
		zs := math.Float32frombits(uint32(buf[4]) | uint32(buf[5])<<8 | uint32(buf[6])<<16 | uint32(buf[7])<<24)
		yn := math.Float32frombits(uint32(buf[8]) | uint32(buf[9])<<8 | uint32(buf[10])<<16 | uint32(buf[11])<<24)
		if !ptkCoordOK(x, zs, yn) {
			dragonDebugf("%s 逐条候选 0x%X 坐标非法，丢弃", t.rails[i].Name, found[i])
			continue
		}
		// ★ 坐标合法还不够：必须离这条龙自己的轨道足够近。
		// 实测踩坑：0x184ABD2C8 这类地址能读出 NaN/下溢值之外的「看起来正常」的
		// 局部坐标（如 (7.8, -5.2, 3.3)），ptkCoordOK 拦不住，锁定后立刻失效，
		// 表现出来就是龙的位置乱跳或冻在某个无关位置。
		// 轨道采样间距约 58m，100m 足以覆盖正常误差。
		ownDist := railDistance(&t.rails[i], float64(x), float64(yn), float64(zs))
		if ownDist > 100 {
			dragonDebugf("%s 逐条候选 0x%X 距自身轨道 %.0fm（>100m），丢弃",
				t.rails[i].Name, found[i], ownDist)
			continue
		}
		t.addrs[i] = found[i]
		t.live[i].Locked = true
		locked++
		dragonLogf("%s 逐条锁定 addr=0x%X 距轨道 %.1fm", t.rails[i].Name, found[i], ownDist)
	}
	t.mu.Unlock()
	// 一条都没锁到时必须留痕：这正是「龙位置不更新 / 一直显示缓存」的开端。
	if locked == 0 {
		dragonLogf("★本轮未锁定任何龙（四元组与逐条兜底都失败），已锁地址保持不变")
	}
}

// readLoop 200ms 直读已锁定的龙地址，更新坐标与模拟状态。
func (t *dragonTracker) readLoop(ctx context.Context, p Platform) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			t.readOnce(p, now)
		}
	}
}

// readOnce 单次直读（从 readLoop 抽出，便于随 ctx 取消）。
//
// 速度判定走时间窗（≥1s 基线）而不是相邻两拍差分：游戏写龙坐标有自己的拍频，
// 200ms 采样经常会读到尚未刷新的旧值，相邻差分得到 0 m/s，于是「正在飞」被判成
// 「静止」，进而触发外推把图标甩到轨道另一头。用 1~3s 基线的平均速度可以抹平拍频。
func (t *dragonTracker) readOnce(p Platform, now time.Time) {
	{
		t.mu.Lock()
		for i, addr := range t.addrs {
			if addr == 0 {
				continue
			}
			buf := readMem(p.Handle(), addr, 12)
			if len(buf) < 12 {
				continue
			}
			x := math.Float32frombits(uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16 | uint32(buf[3])<<24)
			zs := math.Float32frombits(uint32(buf[4]) | uint32(buf[5])<<8 | uint32(buf[6])<<16 | uint32(buf[7])<<24)
			yn := math.Float32frombits(uint32(buf[8]) | uint32(buf[9])<<8 | uint32(buf[10])<<16 | uint32(buf[11])<<24)
			if !ptkCoordOK(x, zs, yn) {
				// 坐标突然非法 = 锁定的地址失效（龙走了/内存重排）。这是「位置卡住」
				// 或「跳到别处」的常见起点，必须留痕，否则只能靠外部抓包猜。
				dragonLogf("%s 锁定地址 0x%X 读到非法坐标 (%.1f, %.1f, %.1f)，跳过本拍",
					t.rails[i].Name, addr, float64(x), float64(zs), float64(yn))
				continue
			}

			// 龙坐标槽的高度分量与轨道 altitude 同口径，不含 elevBias(105)。
			// 玩家坐标才需要减 105；这里减了会让龙整体下沉 105m，层级判定跟着错。
			wx, wy, wz := float64(x), float64(yn), float64(zs)

			// 维护滑动窗口
			win := append(t.win[i], dragonSample{t: now, x: wx, y: wy, z: wz})
			for len(win) > 1 && now.Sub(win[0].t) > dragonWinMax {
				win = win[1:]
			}
			t.win[i] = win

			if len(win) >= 2 && now.Sub(win[0].t) >= dragonWinMin {
				base := win[0]
				dt := now.Sub(base.t).Seconds()
				d := math.Sqrt((wx-base.x)*(wx-base.x) + (wy-base.y)*(wy-base.y) + (wz-base.z)*(wz-base.z))
				speed := d / dt
				wasSim := t.live[i].Simulated

				// 相邻两拍的瞬时位移：5m/s × 0.2s = 1m。单拍跳几十上百米，
				// 说明读到的不是同一个实体（地址指向变了）或坐标被别的东西覆盖，
				// 这是「龙位置疯狂跳动」最直接的证据，必须记下来。
				if !t.lastT[i].IsZero() {
					dtTick := now.Sub(t.lastT[i]).Seconds()
					if dtTick > 0.02 {
						dx := wx - t.last[i][0]
						dy := wy - t.last[i][1]
						dz := wz - t.last[i][2]
						step := math.Sqrt(dx*dx + dy*dy + dz*dz)
						inst := step / dtTick
						if step > 30 {
							dragonLogf("%s ★位置跳变 %.1fm/%.2fs（%.0f m/s） addr=0x%X  (%.1f,%.1f,%.1f)→(%.1f,%.1f,%.1f)",
								t.rails[i].Name, step, dtTick, inst, addr,
								t.last[i][0], -t.last[i][1], t.last[i][2], wx, -wy, wz)
						} else {
							dragonDebugf("%s 单拍 %.2fm/%.2fs 速度 %.2f m/s 窗速 %.2f  pos=(%.1f,%.1f,%.1f)",
								t.rails[i].Name, step, dtTick, inst, speed, wx, -wy, wz)
						}
					}
				}

				switch {
				case speed >= dragonFlySpeed:
					// 进入实测需要连续满足，避免游戏写坐标的突发节奏导致状态抖动
					// （实测四条龙会在 实测↔缓存 之间每几秒翻转一次）。
					t.flyStreak[i]++
					t.stillStreak[i] = 0
					if t.flyStreak[i] >= dragonFlyDebounce || wasSim {
						t.live[i].Simulated = true
					}
					t.moveAt[i] = now
					// 记录轨道弧长与最后有效时刻，地址失效后据此按 5m/s 推算。
					if s, dist := nearestRailT(&t.rails[i], wx, wy, wz); dist < 500 {
						t.railT[i] = s
						t.lastGood[i] = now
						dragonDebugf("%s 窗速 %.2f 弧长 %.0f 距轨道 %.1f", t.rails[i].Name, speed, s, dist)
					} else {
						dragonDebugf("%s 窗速 %.2f 但距轨道 %.1fm > 500，不更新弧长", t.rails[i].Name, speed, dist)
					}
				case speed < dragonStillSpeed:
					t.stillStreak[i]++
					t.flyStreak[i] = 0
					if t.stillStreak[i] >= dragonStillDebounce {
						t.live[i].Simulated = false
					}
				}
				// 2.0 ~ 0.5 m/s 之间是过渡带，保持原状态不动，避免边界抖动。

				if wasSim != t.live[i].Simulated {
					dragonLogf("%s 状态翻转 %s → %s（窗速 %.2f m/s，位移 %.1fm/%.1fs）",
						t.rails[i].Name, simWord(wasSim), simWord(t.live[i].Simulated), speed, d, dt)
				}
			}

			t.last[i] = [3]float64{wx, wy, wz}
			t.lastT[i] = now
			t.live[i].Gx = wx
			t.live[i].Gy = -wy
			t.live[i].Gz = wz
			t.live[i].Mx = wy
			t.live[i].My = wx
			t.live[i].Layer = t.layerOf(i, wz)
			t.live[i].Locked = true
			t.live[i].Updated = now.UnixMilli()

			// 层级变化是前端图标换层、语音播报的触发点。几十秒内反复 18↔19 就说明
			// 坐标本身在 −80m 附近来回穿越，必须连同原始 gz 一起记下来才能定位。
			if lay := t.live[i].Layer; lay != t.lastLay[i] {
				if t.lastLay[i] != 0 {
					dragonLogf("%s ★层级 %d → %d  gz=%.1f（判定阈值 -80） addr=0x%X 距轨道最近点见 dbg",
						t.rails[i].Name, t.lastLay[i], lay, wz, addr)
				}
				t.lastLay[i] = lay
			}

			if t.moveAt[i].IsZero() {
				t.live[i].IdleSec = 0
			} else {
				t.live[i].IdleSec = now.Sub(t.moveAt[i]).Seconds()
			}
		}
		t.mu.Unlock()
	}
}
// dragonDepthsThreshold 是地面/地下的判定阈值。
//
// 龙的真实飞行高度会连续穿越这个值，若直接用单点比较，穿越瞬间会反复横跳
// （实测 gz=-80.4 → -80.2 连续两次翻转）。这里加滞回：进入地下要低于 -85，
// 回到地面要高于 -75，中间 10m 保持原状态。
const (
	dragonDepthsEnter = -85.0 // 低于此值才算进入地下
	dragonDepthsExit  = -75.0 // 高于此值才算回到地面
)

// layerOf 按高度判层级，带滞回避免在阈值附近抖动。
// prev 是上一次的层级（0 表示首次判定，无历史）。
func dragonLayerOf(railLayer int, prev int, gz float64) int {
	if railLayer == 20 {
		return 20
	}
	// 已在地下：要升过 -75 才回地面；已在地上：要降到 -85 才进地下。
	// 中间 10m 保持原状态，消除穿越瞬间的反复翻转。
	if prev == 19 {
		if gz < dragonDepthsExit {
			return 19
		}
		return 18
	}
	if gz < dragonDepthsEnter {
		return 19
	}
	return 18
}

// layerOf 用该龙上一次的层级做滞回。
func (t *dragonTracker) layerOf(i int, gz float64) int {
	return dragonLayerOf(t.rails[i].Layer, t.lastLay[i], gz)
}

// handleDragonsPC GET /dragons — 四条龙的当前坐标。
//
// 必须走 writeJSON：地图页由 GUI 在另一个端口托管（127.0.0.1:8767 起），
// 与核心端口跨源，裸 Encode 不带 Access-Control-Allow-Origin 会被浏览器拦掉，
// 前端只能拿到空列表，四条龙永远显示「未获取」。
func handleDragons(w http.ResponseWriter, r *http.Request) {
	t := dragonTrk
	if t == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "dragon tracker not started"})
		return
	}
	t.mu.RLock()
	items := make([]dragonLive, len(t.live))
	copy(items, t.live)
	now := time.Now()
	for i := range items {
		items[i].Est = nil
		items[i].Next = nil
		if !items[i].Locked {
			continue
		}

		// 当前弧长：优先用推测点，其次最后实测记录的弧长。
		sNow := t.railT[i]
		if !items[i].Simulated && !t.lastGood[i].IsZero() {
			dt := now.Sub(t.lastGood[i]).Seconds()
			if dt > 1 && dt <= dragonEstMaxAge {
				sNow = t.railT[i] + 5*dt
				x, y, z := railAt(&t.rails[i], sNow)
				items[i].Est = &dragonEstimate{
					Gx: x, Gy: -y, Gz: z,
					Mx: y, My: x,
					Layer: t.layerOf(i, z),
					Age:   dt,
				}
			}
		} else if items[i].Simulated && !t.lastGood[i].IsZero() {
			// 正在飞：弧长直接取最后一次实测位置对应的弧长，略补上读坐标的时间差。
			sNow = t.railT[i] + 5*now.Sub(t.lastGood[i]).Seconds()
		}

		n := nextLayerChange(&t.rails[i], sNow)
		if n.Valid {
			items[i].Next = &n
		}
	}
	t.mu.RUnlock()
	writeJSON(w, map[string]any{"ok": true, "ts": time.Now().UnixMilli(), "items": items})
}

// handleDragonsRescanPC POST/GET /dragons/rescan — 手动重扫（传送后地址变化时用）。
func handleDragonsRescan(w http.ResponseWriter, r *http.Request) {
	if dragonTrk != nil {
		if p := currentPlatform(); p != nil {
			go dragonTrk.scanOnce(p)
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

// railAt 按弧长 s 在轨道上插值（超出长度自动取模，闭合轨道）。
func railAt(r *dragonRail, s float64) (float64, float64, float64) {
	if len(r.Points) == 0 || r.TotalLen <= 0 {
		return 0, 0, 0
	}
	s = math.Mod(s, r.TotalLen)
	if s < 0 {
		s += r.TotalLen
	}
	i := sort.SearchFloat64s(r.Cum, s)
	if i <= 0 {
		i = 1
	}
	if i >= len(r.Cum) {
		i = len(r.Cum) - 1
	}
	a, b := r.Points[i-1], r.Points[i]
	seg := r.Cum[i] - r.Cum[i-1]
	f := 0.0
	if seg > 0 {
		f = (s - r.Cum[i-1]) / seg
	}
	return a.X + (b.X-a.X)*f, a.Y + (b.Y-a.Y)*f, a.Z + (b.Z-a.Z)*f
}

// nearestRailT 返回坐标在轨道上的最近点弧长与距离。
//
// ★ 返回顺序是 (弧长, 距离)，两个都是 float64，写反了编译器不会报错。
// 只需要距离时优先用 railDistance，避免再踩「把弧长当距离」的坑。
func nearestRailT(r *dragonRail, x, y, z float64) (float64, float64) {
	best := math.MaxFloat64
	bi := 0
	for i := range r.Points {
		dx, dy, dz := x-r.Points[i].X, y-r.Points[i].Y, z-r.Points[i].Z
		d := dx*dx + dy*dy + dz*dz
		if d < best {
			best = d
			bi = i
		}
	}
	return r.Cum[bi], math.Sqrt(best)
}

// railDistance 只返回坐标到轨道的最短距离（米）。语义明确，避免与弧长混淆。
func railDistance(r *dragonRail, x, y, z float64) float64 {
	_, d := nearestRailT(r, x, y, z)
	return d
}
