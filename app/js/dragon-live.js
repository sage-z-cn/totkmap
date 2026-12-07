/* ============================================================
 * 龙实时位置图层（dragon-live.js）
 * ------------------------------------------------------------
 * 数据：totknavi / totknavi-pc 的 GET /dragons
 *   { ok, items:[{id,name,gx,gy,gz,mx,my,layer,simulated,locked,updated,idleSec,
 *                 est:{gx,gy,gz,mx,my,layer,age}}] }
 *   gx/gy/gz 永远是最后一次**实测**坐标；est 是沿轨道外推的推测位置（可缺省）。
 * 渲染：按当前地图层（18 地上 / 19 地下 / 20 天空）显示已锁定且同层的龙；
 *       simulated=true 画实心脉冲头像（实测在飞）；
 *       simulated=false 画空心圈（实测已停住，坐标是最后实测值）；
 *       有 est 时额外画一个淡色问号圈，表示「按 5m/s 推算现在大概在这」。
 * 开关：跟随当前层「龙的轨迹」分类（与 dragon-layer.js 同一开关），
 *       关闭时实时图标一并隐藏；不再提供右上角独立按钮与校准入口。
 * 说明：龙的飞行轨迹由已有的 dragon-layer.js 负责（侧栏「龙的轨迹」分类），
 *       本模块只画实时位置标记，不重复画线。
 * ============================================================ */
(function () {
  'use strict';

  var CAT_ID = { 18: 229, 19: 230, 20: 231 };
  var LAYER_NAME = { 18: '地上', 19: '地下', 20: '天空' };
  var DRAGONS = [
    { id: 'light', name: '白龙' },
    { id: 'dinraal', name: '奥尔龙' },
    { id: 'naydra', name: '聂尔龙' },
    { id: 'farosh', name: '费罗龙' }
  ];
  var COLORS = {
    light: '#e8e6f0', dinraal: '#ff6b4a', naydra: '#6ec8ff', farosh: '#ffe066'
  };
  /* 面板里的名称用色。白龙原色 #e8e6f0 在深色面板上偏灰，提亮成冷白才够醒目；
   * 其余三条在深底上对比度足够，直接沿用地图图标的颜色，保持视觉一致。 */
  var NAME_COLORS = {
    light: '#f4f2ff', dinraal: '#ff7d5c', naydra: '#7fd4ff', farosh: '#ffd84d'
  };

  var API = (function () {
    var qs = new URLSearchParams(location.search);
    if (qs.get('dragonApi')) return 'http://127.0.0.1:' + qs.get('dragonApi');
    // 宿主注入的真实核心地址优先：核心端口会被占用顺延，写死 8766 会连错。
    if (window.XNAVI_CORE_API) return window.XNAVI_CORE_API;
    // 页面由定位服务自己托管时同源；否则默认 8766。
    if (location.port === '8766' || location.port === '8777') return location.origin;
    return 'http://127.0.0.1:8766';
  })();

  var map = null;
  var group = null;
  var lastItems = [];
  var lastOn = null;
  var lastLayer = null;

  function currentLayer() {
    if (window.TOTK && window.TOTK.state && window.TOTK.state.layer != null) {
      return window.TOTK.state.layer;
    }
    var active = document.querySelector('#layerSwitch button.active');
    return active ? Number(active.getAttribute('data-layer')) : 18;
  }

  /* 与 dragon-layer.js 的 isOn() 同口径：当前层勾了「龙的轨迹」= 显示。 */
  function trailOn() {
    var s = window.TOTK && window.TOTK.state;
    if (!s || !s.selected) return false;
    var id = CAT_ID[currentLayer()];
    return !!(id && s.selected[id]);
  }

  function dragonById(id) {
    for (var i = 0; i < lastItems.length; i++) {
      if (lastItems[i] && lastItems[i].id === id) return lastItems[i];
    }
    return null;
  }

  var toastTimer = null;
  function toast(msg) {
    var el = document.getElementById('toast');
    if (!el) return;
    el.textContent = msg;
    el.classList.remove('hidden');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { el.classList.add('hidden'); }, 2400);
  }

  /* 右下角「移动到龙」按钮：hover 出四条龙，点击只移动视角、不跟随。
   * 菜单在按钮左侧展开；点击条目不收起，方便连续查看多条龙。 */
  function jumpToDragon(id) {
    var def = null;
    for (var i = 0; i < DRAGONS.length; i++) {
      if (DRAGONS[i].id === id) { def = DRAGONS[i]; break; }
    }
    var d = dragonById(id);
    if (!d || d.mx == null || d.my == null) {
      toast('尚未获取' + (def ? def.name : '龙') + '的位置（定位服务未启动或未锁定）');
      return;
    }
    /* 实测停住但仍有推测位置时优先跳到推测点，那更接近龙此刻的实际所在。 */
    var useEst = !!(d.est && d.est.mx != null && d.est.my != null);
    var tgt = useEst ? d.est : d;
    var layer = Number(tgt.layer);
    if (layer && layer !== Number(currentLayer())) {
      if (window.TOTK && window.TOTK.switchLayer) window.TOTK.switchLayer(layer);
      /* 手动锁定目标层，避免实时自动切层立刻把视角拉回玩家所在层。 */
      if (window.LIVENAV && window.LIVENAV.lockLayer && window.LIVENAV.setLayerLock &&
          Number(window.LIVENAV.lockLayer()) !== layer) {
        window.LIVENAV.setLayerLock(layer);
      }
    }
    map.flyTo([tgt.mx, tgt.my], map.getZoom(), { duration: 0.8 });
    toast('已移动到 ' + (d.name || (def && def.name) || '龙') +
      (useEst ? ' · 推测位置（' + Math.round(d.est.age) + ' 秒前实测）' : '') +
      (LAYER_NAME[layer] ? ' · ' + LAYER_NAME[layer] : ''));
  }

  /* 右上角常驻面板：进入页面默认展开，可最小化成 🐉 圆按钮。
   * 面板与按钮互斥显示；状态存 localStorage，下次进入沿用上次选择。 */
  var PANEL_KEY = 'totk.dragonPanel.min';

  function isMinimized() {
    try { return localStorage.getItem(PANEL_KEY) === '1'; } catch (e) { return false; }
  }
  function setMinimized(v) {
    try { localStorage.setItem(PANEL_KEY, v ? '1' : '0'); } catch (e) { /* 隐私模式忽略 */ }
  }

  /* ---- 语音播报 ---- */
  var VOICE_KEY = 'totk.dragonVoice.on';
  /* 每条龙上次所处的层级，用来判定「跨越层级边界」这件事本身。
   * 存 localStorage 是为了跨刷新不重复播报同一侧切换。 */
  var LAYER_KEY = 'totk.dragonVoice.lastLayer';
  var audioCache = {};

  function voiceOn() {
    try { return localStorage.getItem(VOICE_KEY) === '1'; } catch (e) { return false; }
  }
  function setVoiceOn(v) {
    try { localStorage.setItem(VOICE_KEY, v ? '1' : '0'); } catch (e) { /* 忽略 */ }
  }
  function loadLastLayers() {
    try { return JSON.parse(localStorage.getItem(LAYER_KEY) || '{}') || {}; } catch (e) { return {}; }
  }
  function saveLastLayers(m) {
    try { localStorage.setItem(LAYER_KEY, JSON.stringify(m)); } catch (e) { /* 忽略 */ }
  }

  /* 播放预生成的 wav。文件在 assets/voice/<dragon>_<event>.wav。
   * 同一时刻只播一条：新播报会打断上一条，避免多条龙同时跨层时声音叠在一起。 */
  var VOL_KEY = 'totk.dragonVoice.vol';
  var DEFAULT_VOL = 0.45;   // wav 已压到 -26 dBFS RMS，0.45 再降一档，语音提示不盖过游戏音效

  function voiceVolume() {
    try {
      var v = parseFloat(localStorage.getItem(VOL_KEY));
      if (isFinite(v) && v >= 0 && v <= 1) return v;
    } catch (e) { /* 忽略 */ }
    return DEFAULT_VOL;
  }
  function setVoiceVolume(v) {
    v = Math.max(0, Math.min(1, v));
    try { localStorage.setItem(VOL_KEY, String(v)); } catch (e) { /* 忽略 */ }
    /* 立即作用于已缓存的音频元素，下次播放即生效。 */
    for (var k in audioCache) {
      if (audioCache.hasOwnProperty(k)) audioCache[k].volume = v;
    }
  }

  var currentAudio = null;
  function speak(dragon, event) {
    var src = 'assets/voice/' + dragon + '_' + event + '.wav';
    dbg('播报 ' + src);
    try {
      var a = audioCache[src];
      if (!a) {
        a = new Audio(src);
        a.volume = voiceVolume();
        audioCache[src] = a;
      }
      if (currentAudio && currentAudio !== a) {
        try { currentAudio.pause(); currentAudio.currentTime = 0; } catch (e) { /* 忽略 */ }
      }
      currentAudio = a;
      try { a.currentTime = 0; } catch (e) { /* 首次播放可能抛错 */ }
      var p = a.play();
      if (p && p.catch) p.catch(function () { /* 自动播放被拦或文件缺失时静默 */ });
    } catch (e) { /* 音频不可用时不影响地图 */ }
  }

  /* 前端日志：默认静默，需要排查时在控制台执行
   *   localStorage.setItem('totk.dragonDebug','1')
   * 再刷新页面，即可看到层级跨越与播报决策。 */
  function dbgOn() {
    try { return localStorage.getItem('totk.dragonDebug') === '1'; } catch (e) { return false; }
  }
  function dbg(msg) {
    if (dbgOn() && window.console) console.log('[dragon] ' + msg);
  }

  /* 检测层级跨越，跨越时播报。返回最新的 lastLayer 表。 */
  function detectLayerCrossing(items, lastLayers) {
    var next = {};
    for (var i = 0; i < items.length; i++) {
      var d = items[i];
      if (!d || !d.id || !d.locked) continue;
      var cur = Number(d.layer);
      if (!cur) continue;
      var prev = lastLayers[d.id];
      next[d.id] = cur;
      /* 只在 18↔19 之间播报；天空轨(20)不参与。 */
      if (prev == null) {
        dbg(d.id + ' 建立基线 layer=' + cur);
        continue;
      }
      if (prev === cur) continue;
      dbg(d.id + ' 层级 ' + prev + ' → ' + cur + '  gz=' + d.gz +
          ' sim=' + d.simulated + '  gx=' + d.gx.toFixed(1) + ' gy=' + d.gy.toFixed(1));
      if (cur === 18 && (prev === 19 || prev === 20)) speak(d.id, 'surface');
      else if (cur === 19 && prev === 18) speak(d.id, 'depths');
    }
    return next;
  }

  function ensureMenu() {
    if (document.getElementById('dragonPanel')) return;

    var panel = document.createElement('div');
    panel.id = 'dragonPanel';
    panel.className = 'dlg-panel';
    panel.innerHTML =
      '<div class="dlg-panel-head">' +
        '<span class="dlg-panel-title">龙的位置</span>' +
        '<button type="button" class="dlg-panel-min" id="dragonPanelMin" title="最小化">−</button>' +
      '</div>' +
      '<div class="dlg-panel-body" id="dragonPanelBody"></div>' +
      '<label class="dlg-voice" title="龙回到地面或去到地下时，用语音播报一次">' +
        '<input type="checkbox" id="dragonVoiceChk">' +
        '<span>回到地面时语音播报</span>' +
      '</label>' +
      '<div class="dlg-vol" id="dragonVolRow">' +
        '<span class="dlg-vol-label">音量</span>' +
        '<input type="range" id="dragonVolRange" min="0" max="100" step="5">' +
        '<span class="dlg-vol-val" id="dragonVolVal">45%</span>' +
      '</div>';
    document.body.appendChild(panel);

    var fab = document.createElement('button');
    fab.type = 'button';
    fab.id = 'dragonFab';
    fab.className = 'dlg-fab hidden';
    fab.title = '展开龙的位置面板';
    fab.textContent = '🐉';
    document.body.appendChild(fab);

    document.getElementById('dragonPanelMin').addEventListener('click', function (e) {
      e.preventDefault();
      e.stopPropagation();
      setMinimized(true);
      applyPanelState();
    });
    fab.addEventListener('click', function (e) {
      e.preventDefault();
      e.stopPropagation();
      setMinimized(false);
      applyPanelState();
    });

    /* 语音播报勾选：状态存 localStorage，下次进页面沿用。 */
    var chk = document.getElementById('dragonVoiceChk');
    if (chk) {
      chk.checked = voiceOn();
      chk.addEventListener('change', function () {
        setVoiceOn(chk.checked);
        /* 勾选瞬间试听一次，让用户立刻确认音量与声音是否正常。 */
        if (chk.checked) speak('naydra', 'surface');
      });
    }

    /* 音量滑块：拖一下即时试听，方便边听边调。 */
    var rng = document.getElementById('dragonVolRange');
    var val = document.getElementById('dragonVolVal');
    if (rng && val) {
      rng.value = String(Math.round(voiceVolume() * 100));
      val.textContent = rng.value + '%';
      rng.addEventListener('input', function () {
        var v = Number(rng.value) / 100;
        setVoiceVolume(v);
        val.textContent = rng.value + '%';
      });
      /* 松手时试听一次，避免拖动过程中连续播报。 */
      rng.addEventListener('change', function () {
        if (voiceOn()) speak('naydra', 'surface');
      });
    }

    /* 点行 = 移动到龙 */
    document.getElementById('dragonPanelBody').addEventListener('click', function (e) {
      var row = e.target && e.target.closest ? e.target.closest('.dlg-row') : null;
      if (!row || row.classList.contains('off')) return;
      e.stopPropagation();
      jumpToDragon(row.getAttribute('data-id'));
    });

    applyPanelState();
    updateMenu();
  }

  function applyPanelState() {
    var panel = document.getElementById('dragonPanel');
    var fab = document.getElementById('dragonFab');
    if (!panel || !fab) return;
    var min = isMinimized();
    panel.classList.toggle('hidden', min);
    fab.classList.toggle('hidden', !min);
  }

  /* 把秒数写成「2 分 10 秒」/「48 秒」 */
  function fmtEta(sec) {
    if (sec == null || sec < 0) return '—';
    var s = Math.round(sec);
    if (s < 60) return s + ' 秒';
    var m = Math.floor(s / 60);
    var r = s % 60;
    return r ? m + ' 分 ' + r + ' 秒' : m + ' 分';
  }

  function updateMenu() {
    var body = document.getElementById('dragonPanelBody');
    if (!body) return;
    var html = '';
    DRAGONS.forEach(function (def) {
      var d = dragonById(def.id);
      var ok = !!(d && d.locked && d.updated && d.mx != null && d.my != null);
      var sub, etaHtml = '';

      if (ok) {
        var layerName = LAYER_NAME[Number(d.layer)] || '';
        var state;
        if (d.simulated) {
          state = '实测';
        } else if (d.est && d.est.age != null) {
          state = '推测 · ' + Math.round(d.est.age) + 's前';
        } else {
          state = '最后实测';
        }
        /* 位置是最重要的信息：层级单独成段并按层级配色，状态退为次要说明。 */
        var layerCls = Number(d.layer) === 19 ? ' dlg-layer-deep'
          : (Number(d.layer) === 20 ? ' dlg-layer-sky' : ' dlg-layer-surface');
        sub = (layerName ? '<b class="dlg-layer' + layerCls + '">' + layerName + '</b> · ' : '') + state;

        /* 下一次层级切换：去到地下 / 回到地面（天空轨整条同层，不会有切换） */
        var n = d.next;
        if (n && n.valid && n.etaSec >= 0) {
          var label = n.to === 19 ? '去到地下' : '回到地面';
          var tone = n.to === 19 ? ' dlg-eta-down' : ' dlg-eta-up';
          etaHtml = '<span class="dlg-row-eta' + tone + '">' + label + '<br>' + fmtEta(n.etaSec) + '</span>';
        } else if (n === null || n === undefined) {
          etaHtml = '<span class="dlg-row-eta dlg-eta-none">—</span>';
        }
      } else {
        sub = d ? '未锁定' : '未获取';
      }

      html += '<div class="dlg-row' + (ok ? '' : ' off') + '" data-id="' + def.id + '">' +
        '<span class="dlg-row-dot" style="background:' + (COLORS[def.id] || '#fff') + '"></span>' +
        '<span class="dlg-row-main">' +
          '<span class="dlg-row-name" style="color:' + (NAME_COLORS[def.id] || '#dfe4ea') + '">' + def.name + '</span>' +
          '<span class="dlg-row-sub">' + sub + '</span>' +
        '</span>' + etaHtml +
      '</div>';
    });
    body.innerHTML = html;
  }

  var ICONS = {
    light: 'dragon_light.png',
    dinraal: 'dragon_fire.png',
    naydra: 'dragon_ice.png',
    farosh: 'dragon_electric.png'
  };

  function injectCSS() {
    if (document.getElementById('dlg-live-css')) return;
    var st = document.createElement('style');
    st.id = 'dlg-live-css';
    st.textContent =
      '@keyframes dlg-live-pulse{' +
      '0%,100%{filter:drop-shadow(0 0 2px var(--glow)) drop-shadow(0 0 6px var(--glow)) drop-shadow(0 2px 5px rgba(0,0,0,.8));}' +
      '50%{filter:drop-shadow(0 0 8px var(--glow)) drop-shadow(0 0 18px var(--glow)) drop-shadow(0 2px 5px rgba(0,0,0,.8));}' +
      '}' +
      '.dlg-live-marker>div{animation:dlg-live-pulse 1.8s ease-in-out infinite;}' +
      '.dlg-live-marker.dlg-stale>div{animation:none;filter:drop-shadow(0 2px 5px rgba(0,0,0,.8));opacity:.55;}' +
      '.dlg-live-marker.dlg-est>div{animation:none;filter:none;}' +
      '.dlg-est-q{position:absolute;right:-4px;top:-6px;font:700 10px/1 system-ui,sans-serif;color:#fff;' +
      'background:rgba(0,0,0,.72);border:1px solid rgba(255,255,255,.45);border-radius:50%;' +
      'width:12px;height:12px;display:flex;align-items:center;justify-content:center;pointer-events:none;}' +
      /* ---- 右上角龙位置面板 ---- */
      '.dlg-panel{position:fixed;top:52px;right:14px;z-index:1500;width:216px;' +
      'border-radius:10px;background:rgba(20,22,26,.96);border:1px solid rgba(255,255,255,.12);' +
      'box-shadow:0 6px 22px rgba(0,0,0,.55);color:#dfe4ea;font-size:12px;' +
      'backdrop-filter:blur(6px);overflow:hidden;}' +
      '.dlg-panel.hidden{display:none;}' +
      '.dlg-panel-head{display:flex;align-items:center;gap:6px;padding:7px 8px 6px 10px;' +
      'border-bottom:1px solid rgba(255,255,255,.08);user-select:none;}' +
      '.dlg-panel-title{flex:1;font-size:11.5px;font-weight:650;color:#eac27e;letter-spacing:.02em;}' +
      '.dlg-panel-min{width:20px;height:20px;flex:none;border-radius:5px;cursor:pointer;' +
      'border:1px solid rgba(255,255,255,.14);background:transparent;color:#aeb6c0;' +
      'font:600 13px/1 system-ui,sans-serif;display:flex;align-items:center;justify-content:center;padding:0;}' +
      '.dlg-panel-min:hover{background:rgba(234,194,126,.16);color:#fff;border-color:#eac27e;}' +
      '.dlg-panel-body{padding:4px;}' +
      '.dlg-row{display:flex;align-items:center;gap:7px;padding:6px 6px;border-radius:7px;cursor:pointer;}' +
      '.dlg-row:hover{background:rgba(234,194,126,.14);}' +
      '.dlg-row-dot{width:8px;height:8px;border-radius:50%;flex:none;box-shadow:0 0 6px currentColor;}' +
      '.dlg-row-main{flex:1;min-width:0;}' +
      '.dlg-row-name{display:block;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;font-weight:650;}' +
      '.dlg-row-sub{display:block;font-size:10px;color:#aab3bd;font-variant-numeric:tabular-nums;' +
      'white-space:nowrap;overflow:hidden;text-overflow:ellipsis;margin-top:1px;}' +
      /* 层级标签：龙此刻在哪一层是最重要的信息，用高对比色块而不是灰字 */
      '.dlg-layer{display:inline-block;padding:0 4px;border-radius:4px;font-weight:700;font-size:10px;' +
      'line-height:14px;border:1px solid transparent;}' +
      '.dlg-layer-surface{color:#0d1a12;background:#7fe3a0;border-color:#5fc884;}' +
      '.dlg-layer-deep{color:#1a1020;background:#c08ff0;border-color:#a274d8;}' +
      '.dlg-layer-sky{color:#0e1620;background:#8fd4ff;border-color:#6fb8e8;}' +
      '.dlg-row-eta{flex:none;font-size:10px;font-variant-numeric:tabular-nums;' +
      'text-align:right;line-height:1.35;font-weight:600;}' +
      '.dlg-eta-down{color:#d0a2ff;}' +
      '.dlg-eta-up{color:#8fe0ab;}' +
      '.dlg-eta-none{color:#6b7480;font-weight:400;}' +
      '.dlg-row.off{opacity:.42;cursor:default;}' +
      '.dlg-row.off:hover{background:transparent;}' +
      '.dlg-fab{position:fixed;top:52px;right:14px;z-index:1500;width:38px;height:38px;' +
      'border-radius:10px;cursor:pointer;display:flex;align-items:center;justify-content:center;' +
      'font-size:18px;background:rgba(20,22,26,.96);border:1px solid #eac27e;' +
      'box-shadow:0 4px 16px rgba(0,0,0,.55);padding:0;}' +
      '.dlg-fab:hover{background:rgba(234,194,126,.2);}' +
      '.dlg-fab.hidden{display:none;}' +
      '.dlg-voice{display:flex;align-items:center;gap:6px;padding:7px 10px 8px;' +
      'border-top:1px solid rgba(255,255,255,.08);font-size:10.5px;color:#aab3bd;' +
      'cursor:pointer;user-select:none;}' +
      '.dlg-voice:hover{color:#dfe4ea;}' +
      '.dlg-voice input{margin:0;accent-color:#eac27e;cursor:pointer;}' +
      '.dlg-vol{display:flex;align-items:center;gap:6px;padding:0 10px 8px;font-size:10.5px;color:#aab3bd;}' +
      '.dlg-vol-label{flex:none;}' +
      '.dlg-vol input[type=range]{flex:1;min-width:0;height:14px;margin:0;accent-color:#eac27e;cursor:pointer;}' +
      '.dlg-vol-val{flex:none;width:30px;text-align:right;font-variant-numeric:tabular-nums;}' +
      '@media (max-width:720px){.dlg-panel,.dlg-fab{top:auto;bottom:56px;right:10px;}}';
    document.head.appendChild(st);
  }

  function iconFor(d) {
    var file = ICONS[d.id] || 'dragon_light.png';
    var color = COLORS[d.id] || '#ffffff';
    var filled = !!d.simulated;
    var size = filled ? 30 : 24;
    var cls = 'dlg-live-marker' + (filled ? '' : ' dlg-stale');
    var html = '<div style="width:' + size + 'px;height:' + size + 'px;--glow:' + color + ';">' +
      '<img src="assets/icons/' + file + '" width="' + size + '" height="' + size + '" ' +
      'style="display:block;pointer-events:none;"></div>';
    return L.divIcon({
      className: cls,
      html: html,
      iconSize: [size, size],
      iconAnchor: [size / 2, size / 2]
    });
  }

  /* 推测位置图标：同样的龙头像，但半透明 + 虚线描边 + 问号角标，一眼能和实测区分。 */
  function estIconFor(d) {
    var file = ICONS[d.id] || 'dragon_light.png';
    var color = COLORS[d.id] || '#ffffff';
    var size = 22;
    var html = '<div style="position:relative;width:' + size + 'px;height:' + size + 'px;--glow:' + color + ';">' +
      '<img src="assets/icons/' + file + '" width="' + size + '" height="' + size + '" ' +
      'style="display:block;pointer-events:none;opacity:.55;"></div>' +
      '<span class="dlg-est-q">?</span>';
    return L.divIcon({
      className: 'dlg-live-marker dlg-est',
      html: html,
      iconSize: [size, size],
      iconAnchor: [size / 2, size / 2]
    });
  }

  function render(items) {
    lastItems = items || [];
    updateMenu();

    /* 层级跨越检测：只在勾选语音时跑，避免无谓的 localStorage 写入。
     * 首次加载时 lastLayers 为空，detectLayerCrossing 只建立基线不播报。 */
    if (voiceOn() && lastItems.length) {
      saveLastLayers(detectLayerCrossing(lastItems, loadLastLayers()));
    }

    if (!map) return;
    if (group) { map.removeLayer(group); group = null; }

    /* 跟随「龙的轨迹」图层开关：关闭时实时图标也一并隐藏。 */
    if (!trailOn()) return;

    // 通知轨迹图层：有实时位置的龙隐藏静态头像，避免重复。
    var liveIds = {};
    lastItems.forEach(function (d) {
      if (d && d.locked && d.updated) liveIds[d.id] = true;
    });
    if (window.DragonLayer && window.DragonLayer.setLiveIds) {
      window.DragonLayer.setLiveIds(liveIds);
    }

    var layer = currentLayer();
    var g = L.layerGroup();
    var shown = 0;
    lastItems.forEach(function (d) {
      if (!d || !d.locked || !d.updated) return;

      /* 实测标记：只在当前层画。simulated=true 为实心脉冲，false 为空心（最后实测值）。 */
      if (Number(d.layer) === Number(layer) && d.mx != null && d.my != null) {
        var mk = L.marker([d.mx, d.my], { icon: iconFor(d), riseOnHover: true });
        var tip;
        if (d.simulated) {
          tip = d.name + '（实测）';
        } else if (d.idleSec != null) {
          tip = d.name + '（最后实测 ' + Math.round(d.idleSec) + ' 秒前）';
        } else {
          tip = d.name + '（最后实测）';
        }
        tip += '<br>' + Number(d.gx).toFixed(1) + ', ' + Number(d.gy).toFixed(1) + ', ' + Number(d.gz).toFixed(1);
        mk.bindTooltip(tip, { direction: 'top', offset: [0, -10], className: 'mk-label dlg-tip' });
        mk.addTo(g);
        shown++;
      }

      /* 推测标记：沿轨道按 5m/s 外推，独立图层、独立图标，绝不与实测点混用。 */
      var e = d.est;
      if (e && Number(e.layer) === Number(layer) && e.mx != null && e.my != null) {
        var em = L.marker([e.mx, e.my], { icon: estIconFor(d), riseOnHover: true });
        em.bindTooltip(
          d.name + '（推测 · 实测已停 ' + Math.round(e.age) + ' 秒）' +
          '<br>按 5m/s 沿轨道推算，误差随时间放大<br>' +
          Number(e.gx).toFixed(1) + ', ' + Number(e.gy).toFixed(1) + ', ' + Number(e.gz).toFixed(1),
          { direction: 'top', offset: [0, -10], className: 'mk-label dlg-tip' }
        );
        em.addTo(g);
        shown++;
      }
    });
    if (shown > 0) { g.addTo(map); group = g; }
  }

  async function poll() {
    try {
      var r = await fetch(API + '/dragons?t=' + Date.now(), { cache: 'no-store' });
      if (!r.ok) return;
      var j = await r.json();
      if (j && j.ok) render(j.items);
    } catch (e) { /* 服务未启动时静默 */ }
  }

  /* 分类勾选 / 切层都不会触发事件，轮询兜底：开关或图层一变立刻重画，打开时立即取一帧。 */
  function observeState() {
    setInterval(function () {
      var on = trailOn();
      var layer = currentLayer();
      if (on === lastOn && layer === lastLayer) return;
      lastOn = on;
      lastLayer = layer;
      render(lastItems);
      if (on) poll();
    }, 200);
  }

  function init() {
    map = (window.TOTK && window.TOTK.map) || null;
    if (!map) { setTimeout(init, 300); return; }
    injectCSS();
    lastOn = trailOn();
    lastLayer = currentLayer();
    ensureMenu();
    observeState();
    poll();
    setInterval(poll, 1000);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
