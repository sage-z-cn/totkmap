<script setup>
// MapView.vue — 内嵌地图 Tab（GUI 自托管 app/，核心未启动也能浏览）。
//
// 地图源优先级见 useCore.initMapSrc：GUI 本地托管 > 核心 8766 的 /botw/ > 在线站点。
// iframe 用 v-show 常驻挂载（切 Tab 不重载），刷新靠换 src 上的时间戳参数。
import { computed, onMounted } from 'vue'
import * as core from '../composables/useCore'

const hasFrame = computed(() => core.initDone.value && core.mapServerReady.value && !!core.mapSrc.value)

// 跨源 iframe 拿不到 contentWindow，刷新只能靠换 src + 时间戳
const frameSrc = computed(() => {
  const base = core.mapSrc.value
  if (!base) return ''
  const sep = base.includes('?') ? '&' : '?'
  return `${base}${sep}_r=${core.mapRefreshTick.value}`
})

const badgeText = computed(() => core.mapMode.value === 'local' ? '本地' : '在线')
const badgeClass = computed(() => core.mapMode.value === 'local'
  ? 'map-badge local'
  : 'map-badge online')

onMounted(() => { core.initMapSrc() })
</script>

<template>
  <div class="map-view">
    <iframe
      v-show="hasFrame"
      :src="frameSrc"
      title="TOTKnavi Map"
      referrerpolicy="no-referrer"
      class="map-frame"
    ></iframe>

    <!-- 只有“本机无内置地图、改走核心 8766”时才需要等端口 listen；GUI 自带托管随时可看 -->
    <div v-if="core.initDone.value && !hasFrame" class="map-empty">
      <div class="map-empty-icon">🧭</div>
      <div class="map-empty-title">地图准备中</div>
      <div class="map-empty-hint">正在解析本地地图目录；若长时间无响应，可在高级设置里指定离线地图目录。</div>
      <button class="sm-btn" @click="core.refreshMap()">重试</button>
    </div>

    <div class="map-tools">
      <span :class="badgeClass" :title="core.mapMode.value === 'local' ? '使用本机托管的地图，核心未启动也能看' : '本地地图不可用，正在使用在线站点'">
        <i class="dot" :class="core.mapMode.value === 'local' ? 'ok' : 'busy'"></i>{{ badgeText }}
      </span>
      <button class="sm-btn" @click="core.refreshMap()">↻ 刷新</button>
      <button class="sm-btn" @click="core.openMap()">↗ 浏览器打开</button>
    </div>
  </div>
</template>

<style scoped>
.map-view { position: relative; flex: 1; min-height: 0; background: #0d1117; }
.map-frame { position: absolute; inset: 0; width: 100%; height: 100%; border: 0; background: #0d1117; }
.map-empty {
  position: absolute; inset: 0; display: flex; flex-direction: column;
  align-items: center; justify-content: center; gap: 8px; padding: 0 32px; text-align: center;
}
.map-empty-icon { font-size: 28px; opacity: .3; animation: mapPulse 1.6s ease-in-out infinite; }
@keyframes mapPulse { 0%,100% { opacity: .25 } 50% { opacity: .55 } }
.map-empty-title { font-size: var(--fs-md); font-weight: 650; color: var(--text-primary); }
.map-empty-hint { font-size: var(--fs-xs); color: var(--text-muted); line-height: 1.6; max-width: 420px; }
.map-tools {
  position: absolute; top: 8px; right: 8px; z-index: 5;
  display: flex; align-items: center; gap: 5px;
  padding: 4px; border-radius: 9px;
  background: color-mix(in srgb, var(--win-bg) 88%, transparent);
  border: 1px solid var(--border); backdrop-filter: blur(6px);
}
.map-badge {
  display: inline-flex; align-items: center; gap: 5px; height: 22px; padding: 0 8px;
  border-radius: 6px; font-size: var(--fs-xs); font-weight: 600;
  border: 1px solid transparent;
}
.map-badge.local { color: var(--accent); border-color: var(--accent-border); background: var(--accent-soft); }
.map-badge.online { color: var(--status-ok); border-color: var(--border); background: var(--subtle-bg); }
</style>
