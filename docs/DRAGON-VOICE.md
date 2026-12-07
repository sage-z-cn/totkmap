# 龙位置语音播报（Piper TTS）

面板底部「回到地面时语音播报」勾选项所用的语音，由 Piper TTS 离线预生成，
产物已入库，运行时不依赖 Python 环境。

## 产物

`app/assets/voice/` 下 6 个 wav（22.05 kHz / 单声道 / 16 bit）：

| 文件 | 内容 | 时长 |
| --- | --- | --- |
| `naydra_surface.wav` | 聂尔龙回到地面了 | 1.68 s |
| `naydra_depths.wav` | 聂尔龙去到地下了 | 1.93 s |
| `dinraal_surface.wav` | 奥尔龙回到地面了 | 1.58 s |
| `dinraal_depths.wav` | 奥尔龙去到地下了 | 1.67 s |
| `farosh_surface.wav` | 费罗龙回到地面了 | 1.58 s |
| `farosh_depths.wav` | 费罗龙去到地下了 | 1.57 s |

白龙（`light`）只在天空层飞，轨道整条同层，没有层级切换，所以不生成语音。

## 重新生成

### 1. 安装 Piper TTS

```bash
pip install piper-tts
```

Python 3.13 有现成 Windows wheel（`piper_tts-1.9.0-cp39-abi3-win_amd64.whl`）。

`piper-tts[zh]` 扩展包当前会因哈希校验失败装不上，不必装 —— 下面的 `huayan` 模型
自带中文音素表，直接可用。另外两个中文模型（`chaowen`、`xiao_ya`）依赖 g2pW，
缺它时合成会报 `Chinese lookup tables not found`。

### 2. 下载中文模型

只有 `zh_CN-huayan-medium` 可直接使用：

```bash
curl -L -o zh_CN-huayan-medium.onnx \
  https://huggingface.co/rhasspy/piper-voices/resolve/main/zh/zh_CN/huayan/medium/zh_CN-huayan-medium.onnx
curl -L -o zh_CN-huayan-medium.onnx.json \
  https://huggingface.co/rhasspy/piper-voices/resolve/main/zh/zh_CN/huayan/medium/zh_CN-huayan-medium.onnx.json
```

模型 63,221,984 字节。HuggingFace 直连较慢，中断后用 `curl -C -` 续传，
文件大小不足时 onnxruntime 会报 `INVALID_PROTOBUF: Protobuf parsing failed`。

### 3. 生成

```python
import wave, warnings
warnings.filterwarnings('ignore')
from piper import PiperVoice

v = PiperVoice.load('zh_CN-huayan-medium.onnx',
                    config_path='zh_CN-huayan-medium.onnx.json')

JOBS = [
    ('naydra',  'surface', '聂尔龙回到地面了'),
    ('naydra',  'depths',  '聂尔龙去到地下了'),
    ('dinraal', 'surface', '奥尔龙回到地面了'),
    ('dinraal', 'depths',  '奥尔龙去到地下了'),
    ('farosh',  'surface', '费罗龙回到地面了'),
    ('farosh',  'depths',  '费罗龙去到地下了'),
]
for dragon, event, text in JOBS:
    with wave.open('app/assets/voice/%s_%s.wav' % (dragon, event), 'wb') as w:
        v.synthesize_wav(text, w)
```

`import piper` 会告警包已改名 `piper_tts`，1.x 内不影响使用。

## 前端行为

`app/js/dragon-live.js` 的 `detectLayerCrossing()` 比较每轮 `/dragons` 返回的 `layer`
与上一轮记录（存 `localStorage['totk.dragonVoice.lastLayer']`），跨越时播放对应 wav：

- `19 → 18`：播 `surface`
- `18 → 19`：播 `depths`
- 涉及天空层 `20` 的跨层只在落到 `18` 时播 `surface`，升到 `20` 不播
- 首次加载无历史记录，只建立基线不播报
- 同一时刻只播一条，新播报打断上一条

勾选状态存 `localStorage['totk.dragonVoice.on']`，勾选瞬间会试听一次
`naydra_surface.wav`，方便确认音量。
