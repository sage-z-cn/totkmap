"""龙位置跳动诊断：抓 /dragons 找出跳变，并对照核心日志的时间点。

用法：
  python diag_dragon_jump.py [秒数]

输出：
  1. 每一次"单拍位移 > 阈值"或"层级翻转"的详细记录
  2. 与日志文件同时间段的 [dragon] 行，按时间对齐打印
"""
import json, urllib.request, time, math, sys, os, re

SECS = int(sys.argv[1]) if len(sys.argv) > 1 else 120
LOG = r'D:\GameLibray\totk\TOTKNavi-PC-v4.0.0-rc3\totknavi-core-out.log'
JUMP_M = 30.0        # 单拍位移超过这个就算跳变
LAYER_CHANGE = True

def get(p):
    return json.load(urllib.request.urlopen('http://127.0.0.1:8766' + p))

events = []
prev = {}
print('抓取 %d 秒...' % SECS)
t0 = time.time()
while time.time() - t0 < SECS:
    try:
        d = get('/dragons')
    except Exception:
        time.sleep(1); continue
    ts = d['ts'] / 1000.0
    for it in d['items']:
        k, cur = it['id'], (it['gx'], it['gy'], it['gz'])
        if k in prev:
            p = prev[k]
            dt = ts - p['ts']
            dist = math.dist(cur, p['pos'])
            if dt > 0 and dist > JUMP_M:
                events.append((ts, 'JUMP', k, dist, dt, p['pos'], cur, p['layer'], it['layer']))
                print('★ 跳变 %-6s %.1fm / %.2fs (%.0f m/s) 层 %d→%d  (%.1f,%.1f,%.1f)→(%.1f,%.1f,%.1f)' % (
                    k, dist, dt, dist/dt, p['layer'], it['layer'],
                    p['pos'][0], p['pos'][1], p['pos'][2], cur[0], cur[1], cur[2]))
            if LAYER_CHANGE and it['layer'] != p['layer']:
                events.append((ts, 'LAYER', k, 0, dt, p['pos'], cur, p['layer'], it['layer']))
                print('◆ 层级 %-6s %d → %d   gz=%.1f  sim=%s  位移 %.1fm/%.2fs' % (
                    k, p['layer'], it['layer'], it['gz'], it['simulated'], dist, dt))
        prev[k] = {'ts': ts, 'pos': cur, 'layer': it['layer']}
    time.sleep(0.4)

print()
print('=' * 70)
print('共 %d 个事件' % len(events))
if not events:
    print('未发现跳变或层级翻转。若地图上仍在跳，说明跳动发生在前端渲染或 API 之外。')
    sys.exit(0)

# 对照日志
print()
print('=== 核心日志中同时间段的 [dragon] 记录 ===')
if not os.path.exists(LOG):
    print('日志文件不存在：%s' % LOG)
    sys.exit(0)

first_ts = min(e[0] for e in events) - 5
last_ts = max(e[0] for e in events) + 5
pat = re.compile(r'^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{3})\s+(.*)$')
shown = 0
with open(LOG, encoding='utf-8', errors='replace') as f:
    for line in f:
        m = pat.match(line.rstrip('\n'))
        if not m:
            continue
        try:
            lt = time.mktime(time.strptime(m.group(1)[:19], '%Y-%m-%d %H:%M:%S')) + int(m.group(1)[20:23])/1000.0
        except Exception:
            continue
        if first_ts <= lt <= last_ts and ('[dragon' in m.group(2) or '★' in m.group(2)):
            print('  ' + line.rstrip())
            shown += 1
if shown == 0:
    print('  （该时段无 [dragon] 记录）')
